package deepai

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wild-work/internal/auth"
)

// TestCheckinPersistSurvivesRestart 方案 A：签到环落盘后，新进程（新 Client）首个触达即恢复，
// 不再「重启即丢」。验证 nonce / ackedAt 随 auth 文件的 extra 往返。
func TestCheckinPersistSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "deepai-a.json")

	resp := &theosResponder{handles: []func(http.ResponseWriter){
		statusOK(theosJSON("120", "2026-12-07T03:00:00+00:00", "n-persist")),
	}}
	c1 := newTheosServer(t, resp)
	a := &auth.Auth{Kind: KindName, UID: "dai-a", AccessToken: "k", FilePath: path}
	// 走推理前补签：拉 nonce + 本请求回传 ⇒ ackedAt 落位并落盘。
	nonce, _, carry := c1.ensureCheckIn(a, time.Now())
	if !carry || nonce != "n-persist" {
		t.Fatalf("ensureCheckIn=(%q, carry=%v)，期望携带 n-persist", nonce, carry)
	}
	// 落盘：auth 文件的 extra 里应带签到快照。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读回 auth 文件：%v", err)
	}
	var doc struct {
		Auth struct {
			Extra map[string]string `json:"extra"`
		} `json:"auth"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析 auth 文件：%v", err)
	}
	snapRaw := doc.Auth.Extra[checkinExtraKey]
	if snapRaw == "" {
		t.Fatalf("auth 文件 extra 未写签到快照：%s", string(raw))
	}
	var snap checkinSnapshot
	if err := json.Unmarshal([]byte(snapRaw), &snap); err != nil {
		t.Fatalf("解析快照：%v", err)
	}
	if snap.Nonce != "n-persist" || snap.Seconds != 600 || snap.AckedAt == "" {
		t.Fatalf("快照字段不全：%+v", snap)
	}

	// 模拟重启：新 Client + 只从磁盘 extra 重建的 auth（进程内状态归零）。
	a2 := &auth.Auth{Kind: KindName, UID: "dai-a", AccessToken: "k", FilePath: path,
		Extra: map[string]string{checkinExtraKey: snapRaw}}
	c2 := New()
	c2.ensureRestored(a2)

	st := c2.stateOf("dai-a")
	c2.states.mu.Lock()
	gotNonce, gotAcked, gotSeconds := st.nonce, st.ackedAt, st.seconds
	c2.states.mu.Unlock()
	if gotNonce != "n-persist" {
		t.Fatalf("重启后 nonce=%q，期望 n-persist（TTL 内应恢复）", gotNonce)
	}
	if gotSeconds != 600 || gotAcked.IsZero() {
		t.Fatalf("重启后 seconds=%d ackedAt=%v，期望 600 / 非零", gotSeconds, gotAcked)
	}
}

// TestCheckinRestoreDropsStaleNonce nonce 超过自身下发周期（attemptAt + seconds）不恢复，
// 走下轮新拉——绝不带过期 nonce 打上游。
func TestCheckinRestoreDropsStaleNonce(t *testing.T) {
	stale := checkinSnapshot{
		Nonce:     "n-old",
		Seconds:   600,
		AttemptAt: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
		AckedAt:   time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
	}
	raw, _ := json.Marshal(stale)
	a := &auth.Auth{Kind: KindName, UID: "dai-a", AccessToken: "k",
		Extra: map[string]string{checkinExtraKey: string(raw)}}
	c := New()
	c.ensureRestored(a)
	st := c.stateOf("dai-a")
	c.states.mu.Lock()
	gotNonce := st.nonce
	c.states.mu.Unlock()
	if gotNonce != "" {
		t.Fatalf("过期 nonce 被恢复成 %q，应丢弃", gotNonce)
	}
}

// TestEnsureCheckInPullsAndReturnsOnFirstInference 方案 B：对齐状态不明时（新号 / 重启后），
// 首个推理前先补一次 /theos 拉 nonce，并让**本请求**回传它——首个推理即对齐。
func TestEnsureCheckInPullsAndReturnsOnFirstInference(t *testing.T) {
	var chatCheckIn []string
	var theosCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == PathTheos {
			theosCalls++
			_, _ = io.WriteString(w, theosJSON("100", "2026-12-07T03:00:00+00:00", "n-hot"))
			return
		}
		chatCheckIn = append(chatCheckIn, r.Header.Get(HeaderCheckIn))
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	c := New()
	c.Origin = srv.URL
	a := testAuth("dai-a", "k", "")

	rc, status, errBody, err := c.ChatStream(a, []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil || status != http.StatusOK {
		t.Fatalf("首条对话 status=%d err=%v body=%s", status, err, string(errBody))
	}
	_ = rc.Close()
	if theosCalls != 1 {
		t.Fatalf("theos 预探测=%d 次，期望 1", theosCalls)
	}
	if len(chatCheckIn) != 1 || chatCheckIn[0] != "n-hot" {
		t.Fatalf("首个对话应携带刚拉到的 nonce，实际 %v", chatCheckIn)
	}

	// 紧接着的第二条对话：ackedAt 已刷新（seconds/2 内），不再探测、不再回传。
	rc2, status2, _, err2 := c.ChatStream(a, []byte(`{"model":"m","messages":[{"role":"user","content":"again"}]}`))
	if err2 != nil || status2 != http.StatusOK {
		t.Fatalf("第二条 status=%d err=%v", status2, err2)
	}
	_ = rc2.Close()
	if theosCalls != 1 {
		t.Fatalf("第二条后 theos 预探测累计=%d，期望仍为 1（seconds/2 节流）", theosCalls)
	}
	if len(chatCheckIn) != 2 || chatCheckIn[1] != "" {
		t.Fatalf("第二条不应再回传 nonce，实际 %v", chatCheckIn)
	}
}

// TestEnsureCheckInRefusedLocksNoRepeatProbe 补签命中 check_in_refused ⇒ 6h 静默锁，
// 后续对话不再预探测（不重复撞上游、不重复烧当日预算）。
func TestEnsureCheckInRefusedLocksNoRepeatProbe(t *testing.T) {
	var theosCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == PathTheos {
			theosCalls++
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":"check_in_refused"}}`)
			return
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	c := New()
	c.Origin = srv.URL
	a := testAuth("dai-a", "k", "")

	rc, status, _, err := c.ChatStream(a, []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil || status != http.StatusOK {
		t.Fatalf("补签失败不应阻断对话：status=%d err=%v", status, err)
	}
	_ = rc.Close()
	if c.refusedUntil("dai-a").IsZero() {
		t.Fatalf("check_in_refused 应打上静默锁")
	}
	// 锁内再来一条：不再探测 /theos。
	rc2, _, _, err2 := c.ChatStream(a, []byte(`{"model":"m","messages":[{"role":"user","content":"again"}]}`))
	if err2 != nil {
		t.Fatalf("锁内对话 err=%v", err2)
	}
	_ = rc2.Close()
	if theosCalls != 1 {
		t.Fatalf("静默锁内 theos 探测累计=%d，期望仍为 1（锁未过不再撞）", theosCalls)
	}
}

// TestCheckinSnapshotRoundTrip 快照编解码零值安全（空时间写空串、可逆）。
func TestCheckinSnapshotRoundTrip(t *testing.T) {
	st := &acctState{nonce: "n", seconds: 600, attemptAt: time.Now().UTC().Truncate(time.Second),
		ackedAt: time.Now().UTC().Truncate(time.Second)}
	s := checkinSnapshot{Nonce: st.nonce, Seconds: st.seconds, AttemptAt: fmtTime(st.attemptAt),
		AckedAt: fmtTime(st.ackedAt)}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "refused_until") {
		t.Fatalf("零值 refusedUntil 应省略：%s", string(raw))
	}
	var back checkinSnapshot
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.Nonce != "n" || back.Seconds != 600 || parseTime(back.AckedAt).IsZero() {
		t.Fatalf("往返不一致：%+v", back)
	}
}
