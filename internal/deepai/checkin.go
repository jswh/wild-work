package deepai

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"wild-work/internal/auth"
)

// 签到环（nonce 回传）与额度短路用的账号状态。
//
// 状态分两部分：**进程内**的 acctState（本轮会话的环）+ **落盘**的快照（方案 A，2026-12-07：
// 重启后从 auth 文件恢复，不再「重启即丢」）。落盘的动机来自实测：上游把账号对齐到真模型
// 的判据按（账号, 机器指纹）记忆，回传 nonce 是建立对齐的动作——进程重启后状态归零时，
// 要等下一轮 10 分钟的余额探测才补得回回传，窗口内的推理全部落到慢的替身分支；被拒时
// （check_in_refused，当日重启签到预算耗尽）甚至会整段时间停在替身。落盘后：重启不重置环、
// 不重复烧当日预算，首个请求即可按原节奏继续签到。
//
// 落盘的安全边界：nonce 带 TTL 校验——快照里的 nonce 只有在其下发周期内才恢复使用，
// 过期的直接丢弃走新一轮（不带过期 nonce 打上游，避免把过期 nonce 撞成 check_in_refused）。

const (
	// checkinMinInterval 两次回传的最小间隔：上游要求 seconds/2，这里再多一道 30s 兜底
	// （秒数异常大时不被连续触发；「宁可慢一点也别多打」）。
	checkinMinInterval = 30 * time.Second
	// checkinRefusedLock 命中 `check_in_refused` 后的静默锁时长（spec §7.2）。
	checkinRefusedLock = 6 * time.Hour
	// 检查默认周期（上游没下发时）与推理前补签的时间预算。
	checkinDefaultSeconds = 600
	// checkinHotPathBudget 推理前补签（ensureCheckIn）的 /theos 时间预算。
	// 有这道闸：重启/间隔后首条对话最多等这么久就对齐，不拖到余额探测的 120s 总超时。
	checkinHotPathBudget = 10 * time.Second
)

// acctState 单账号的签到 / 余额 / 转发状态（零值即「什么都没学到」）。
type acctState struct {
	nonce        string    // 上一轮下发、尚未回传的 nonce
	seconds      int       // 上游要求的回传周期
	attemptAt    time.Time // 上次真正带 nonce 打 /theos 的时刻（30s 兜底间隔）
	ackedAt      time.Time // 上次回传成功的时刻（seconds/2 节流）
	refusedUntil time.Time // 静默锁到期（命中 check_in_refused 后）
	lastRelay    time.Time // 最近一次对话转发（beacon 的 pi 字段）
	refreshAt    time.Time // 余额刷新点（额度短路的恢复点）
	remain       int64     // 上一次读到的余额（被拒时回填，避免「待刷新」噪音）
	hasRemain    bool
}

// ttlOf 该账号的签到回传周期（上游没下发 seconds 时按默认 600s）。
func ttlOf(st *acctState) time.Duration {
	ttl := time.Duration(st.seconds) * time.Second
	if ttl <= 0 {
		ttl = checkinDefaultSeconds * time.Second
	}
	return ttl
}

// checkinDue 判断此刻是否该回传 nonce（纯读，调用方持锁）。
//
// 三条与桌面端一致的规则：静默锁未过 ⇒ 不签；回传成功未满 seconds/2 ⇒ 不签；
// 距上次尝试不足 30s ⇒ 不签。额外一条：还没有 nonce（首次探测）⇒ 没有可回传的东西。
func (st *acctState) checkinDue(now time.Time) bool {
	if st == nil || st.nonce == "" {
		return false
	}
	if !st.refusedUntil.IsZero() && now.Before(st.refusedUntil) {
		return false
	}
	if !st.ackedAt.IsZero() {
		if now.Sub(st.ackedAt) < ttlOf(st)/2 {
			return false
		}
	}
	if !st.attemptAt.IsZero() && now.Sub(st.attemptAt) < checkinMinInterval {
		return false
	}
	return true
}

// beacons 组装 `X-DeepAI-Code-Beacon`：`v=<版本>;up=<进程存活秒>;pi=<0|1>`。
//
// `pi` = 「最近有没有在转发对话」：上游据此判断客户端是不是真的在用（桌面端同形）。
// 窗口取 seconds（默认 600s）——超过一个签到周期没转发就连它也算「闲置」，这是如实的。
// beaconLocked 组装 beacon 头（调用方持 states.mu；c.started 创建后只读，无需再取锁）。
func (c *Client) beaconLocked(st *acctState, now time.Time) string {
	pi := 0
	if !st.lastRelay.IsZero() && now.Sub(st.lastRelay) < ttlOf(st) {
		pi = 1
	}
	up := int64(now.Sub(c.started).Seconds())
	if c.started.IsZero() || up < 0 {
		up = 0
	}
	return fmt.Sprintf("v=%s;up=%d;pi=%d", AppVersion, up, pi)
}

// stateOf 取（必要时创建）账号状态。
func (c *Client) stateOf(uid string) *acctState {
	c.states.mu.Lock()
	defer c.states.mu.Unlock()
	return c.stateLocked(uid)
}

// stateLocked 同 stateOf，但要求调用方已持 states.mu（避免同一把锁重入死锁）。
func (c *Client) stateLocked(uid string) *acctState {
	if c.states.m == nil { // 零值 Client（测试里的结构体字面量）也能用
		c.states.m = make(map[string]*acctState)
	}
	st := c.states.m[uid]
	if st == nil {
		st = &acctState{}
		c.states.m[uid] = st
	}
	return st
}

// beginCheckin 在发请求**之前**决定这一步要不要回传 nonce，并写回「尝试时刻」。
//
// 返回 (要回传的 nonce, beacon 头值, 是否回传)。注意 `attemptAt` 只在实际回传时推进：
// 首次探测（无 nonce 可回传）不该占用 30s 兜底间隔，否则第一轮之后的首次回传会被无谓推迟。
func (c *Client) beginCheckin(uid string, now time.Time) (string, string, bool) {
	st := c.stateOf(uid)
	c.states.mu.Lock()
	defer c.states.mu.Unlock()
	due := st.checkinDue(now)
	beacon := c.beaconLocked(st, now)
	// 每次探测都算一次「尝试」：30s 兜底间隔防的是「连续两次探测」而不是「连续两次回传」，
	// 否则刚拿到 nonce 的那一轮会被立刻回传（上游看到的就是高频签到）。
	st.attemptAt = now
	if !due {
		return "", beacon, false
	}
	return st.nonce, beacon, true
}

// finishCheckin 请求成功后推进环：记住新 nonce（下一轮回传）与成功时刻。
func (c *Client) finishCheckin(uid string, now time.Time, info theosInfo, acked bool) {
	st := c.stateOf(uid)
	c.states.mu.Lock()
	defer c.states.mu.Unlock()
	if info.CheckIn != nil {
		st.nonce = info.CheckIn.Nonce
		if info.CheckIn.Seconds > 0 {
			st.seconds = info.CheckIn.Seconds
		}
	}
	if acked && info.CheckIn != nil {
		st.ackedAt = now
	}
	if ra, err := time.Parse(time.RFC3339, strings.TrimSpace(info.RefreshAt)); err == nil {
		st.refreshAt = ra
	}
	if v, err := balanceInt(info.Balance); err == nil {
		st.remain, st.hasRemain = v, true
	}
	// **不**在这里清 refusedUntil：被拒的那一轮之后，下一轮「不带 nonce 的余额探测」照样
	// 能拿到 200（被拒的只是回传动作），若在这里解锁，6h 静默锁会被每 10 分钟的刷新
	// 立刻抹掉 ⇒ 又变成每轮都往上游撞一次 check_in_refused。锁只按时间自然到期。
}

// lockCheckin 打静默锁（命中 `check_in_refused`）。
func (c *Client) lockCheckin(uid string, now time.Time, d time.Duration) {
	st := c.stateOf(uid)
	c.states.mu.Lock()
	defer c.states.mu.Unlock()
	st.refusedUntil = now.Add(d)
}

// refusedUntil 返回静默锁到期时刻（零值 = 未锁；测试与诊断用）。
func (c *Client) refusedUntil(uid string) time.Time {
	st := c.stateOf(uid)
	c.states.mu.Lock()
	defer c.states.mu.Unlock()
	return st.refusedUntil
}

// lastTheosInfo 用内存里的上一份余额拼一个响应（签到被拒时的兜底）。
func (c *Client) lastTheosInfo(uid string) (theosInfo, error) {
	st := c.stateOf(uid)
	c.states.mu.Lock()
	defer c.states.mu.Unlock()
	if !st.hasRemain {
		// 从没读到过余额就被拒：没有可回填的东西，如实报错让面板显示「待刷新」。
		return theosInfo{}, errCreditsUnreadable
	}
	return theosInfo{Enabled: true, Balance: fmt.Sprintf("%d", st.remain)}, nil
}

// markRelay 记录一次对话转发（beacon 的 `pi` 字段据此判断「最近有没有在干活」）。
func (c *Client) markRelay(uid string) {
	if uid == "" {
		return
	}
	st := c.stateOf(uid)
	c.states.mu.Lock()
	defer c.states.mu.Unlock()
	st.lastRelay = time.Now()
}

// isCheckInRefused 判断 403 体是不是签到被拒（与其它 403 区分：那些要罚号）。
func isCheckInRefused(body []byte) bool {
	return strings.Contains(strings.ToLower(string(body)), "check_in_refused")
}

// states 是 Client 上的账号状态表（惰性初始化，零值可用）。
type states struct {
	mu       sync.Mutex
	m        map[string]*acctState
	restored map[string]bool // 已从落盘快照恢复过的账号（惰性恢复，见 ensureRestored）
}

// checkinExtraKey 签到快照在 auth.Auth.Extra 里的键。旧凭证无此键 ⇒ 等同「重启即丢」。
const checkinExtraKey = "deepai.checkin"

// checkinSnapshot 落盘的签到状态。时间用 RFC3339 字符串（零值写空串）。
type checkinSnapshot struct {
	Nonce        string `json:"nonce,omitempty"`
	Seconds      int    `json:"seconds,omitempty"`
	AttemptAt    string `json:"attempt_at,omitempty"`
	AckedAt      string `json:"acked_at,omitempty"`
	RefusedUntil string `json:"refused_until,omitempty"`
}

// checkinBudgetCtx 推理前补签的 10s 预算上下文（独立于请求上下文：补签失败/超时不拖死对话）。
func checkinBudgetCtx() context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), checkinHotPathBudget)
	_ = cancel // http.Client 在请求结束后释放；超时触发时依赖 ctx 的 deadline 生效
	return ctx
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}
	}
	return t
}

// restoreCheckinLocked 把快照写回 acctState（调用方持 states.mu）。nonce 仅在
// 其下发周期内恢复（attemptAt + seconds）；过期或周期未知一律丢弃，走下轮新拉。
func restoreCheckinLocked(st *acctState, s checkinSnapshot, now time.Time) {
	st.seconds = s.Seconds
	st.attemptAt = parseTime(s.AttemptAt)
	st.ackedAt = parseTime(s.AckedAt)
	st.refusedUntil = parseTime(s.RefusedUntil)
	if s.Nonce == "" || s.Seconds <= 0 || st.attemptAt.IsZero() {
		return // 没 nonce / 周期未知 ⇒ 不恢复 nonce（宁多一轮，不撞过期）
	}
	if now.Sub(st.attemptAt) < time.Duration(s.Seconds)*time.Second {
		st.nonce = s.Nonce
	}
}

// ensureRestored 惰性把该账号的落盘签到快照读回内存（每个账号首次触达时一次）。
func (c *Client) ensureRestored(a *auth.Auth) {
	if a == nil {
		return
	}
	uid := uidOf(a)
	if uid == "" {
		return
	}
	c.states.mu.Lock()
	defer c.states.mu.Unlock()
	if c.states.restored == nil {
		c.states.restored = make(map[string]bool)
	}
	if c.states.restored[uid] {
		return
	}
	c.states.restored[uid] = true
	raw := strings.TrimSpace(a.Extra[checkinExtraKey])
	if raw == "" {
		return
	}
	var s checkinSnapshot
	if json.Unmarshal([]byte(raw), &s) != nil {
		return
	}
	restoreCheckinLocked(c.stateLocked(uid), s, time.Now())
}

// persistCheckin 把当前账号的签到环写回落盘（auth 文件）。失败只记日志不阻断（
// 内存已更新，本次可用；下次启动会重新学）。日志只打 uid（零凭据红线）。
func (c *Client) persistCheckin(a *auth.Auth) {
	if a == nil {
		return
	}
	uid := uidOf(a)
	st := c.stateOf(uid)
	c.states.mu.Lock()
	s := checkinSnapshot{
		Nonce:        st.nonce,
		Seconds:      st.seconds,
		AttemptAt:    fmtTime(st.attemptAt),
		AckedAt:      fmtTime(st.ackedAt),
		RefusedUntil: fmtTime(st.refusedUntil),
	}
	c.states.mu.Unlock()
	b, err := json.Marshal(s)
	if err != nil {
		return
	}
	a.Lock()
	if a.Extra == nil {
		a.Extra = make(map[string]string)
	}
	a.Extra[checkinExtraKey] = string(b)
	a.Unlock()
	if err := a.SaveAtomic(); err != nil {
		log.Printf("deepai 签到状态落盘失败（本次仍可用）uid=%s err=%v", uid, err)
	}
}

// ensureCheckIn 在推理请求之前保证签到环就绪（方案 B，对齐参考实现的推理前补签）。
//
// 返回 (可回传的 nonce, beacon 头值, 本请求是否回传)。三种情形：
//   - 静默锁未过 / 刚回传成功（ackedAt 在 seconds/2 内）⇒ 按既有节奏放行（可能因 due 回传）；
//   - 对齐状态不明（从未回传成功，或已过半个周期）⇒ 先打一次 /theos 拉新 nonce，并把本轮
//     attemptAt 让出来，让**本请求**立即回传它——重启/间隔后的首个推理即对齐，不落替身窗口；
//   - 拉取失败（网络/5xx）⇒ 记日志，本请求不带签到头（与现状一致，不阻断对话）。
func (c *Client) ensureCheckIn(a *auth.Auth, now time.Time) (string, string, bool) {
	uid := uidOf(a)
	st := c.stateOf(uid)
	c.states.mu.Lock()
	locked := !st.refusedUntil.IsZero() && now.Before(st.refusedUntil)
	fresh := !st.ackedAt.IsZero() && now.Sub(st.ackedAt) < ttlOf(st)/2
	c.states.mu.Unlock()
	if locked || fresh {
		return c.beginCheckin(uid, now)
	}
	if _, err := c.probeTheosCtx(checkinBudgetCtx(), a); err != nil {
		log.Printf("deepai 推理前补签失败（本次不带签到头）uid=%s err=%v", uid, err)
		c.states.mu.Lock()
		beacon := c.beaconLocked(c.stateLocked(uid), now)
		c.states.mu.Unlock()
		return "", beacon, false
	}
	// 让本请求立即回传刚拉到的 nonce：拉取不算「回传尝试」，清掉 30s 兜底间隔。
	c.states.mu.Lock()
	st.attemptAt = time.Time{}
	c.states.mu.Unlock()
	nonce, beacon, due := c.beginCheckin(uid, now)
	if due {
		// 回传即签到：先记成功时刻（本次请求把 nonce 交给上游），再用 seconds/2 节流。
		c.states.mu.Lock()
		st.ackedAt = now
		c.states.mu.Unlock()
		c.persistCheckin(a)
	}
	return nonce, beacon, due
}

// isTheosExhausted 判断 403 体是不是「计量模型额度耗尽」（theos_exhausted / network_bound）。
//
// `network_bound` 一并算：它的语义是「这枚 Key 绑定的出口机额度也耗尽了」，恢复点同样是
// `refresh_at`（与检查「本地出口能否复用」无关），所以短路口径同一条。
func isTheosExhausted(body []byte) bool {
	s := strings.ToLower(string(body))
	return strings.Contains(s, "theos_exhausted") || strings.Contains(s, "network_bound")
}
