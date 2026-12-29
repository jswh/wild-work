// Package deviceprofile synthesizes and maintains the 23-field TuringShield
// device profile that the WorkBuddy desktop client reports to the upstream
// anti-fraud SDK.
//
// The profile is derived from a per-account seed so that every account presents a
// stable, distinct machine identity. All seed-derived fields are frozen once the
// profile is generated; only the volatile generation timestamp (field "16") is
// refreshed at token-handoff time. Rewriting any other field would look like the
// machine changed, which is exactly what triggers upstream risk control.
//
// The reference algorithm lives in the upstream manager tool
// (workbuddy-manager/tools/turing-token/turing_token.py: build_base_profile).
// We intentionally do NOT reproduce Python's Mersenne-Twister draw sequence — we
// only need a deterministic, plausible, self-consistent profile, not a byte match.
// A fixed splitmix64 generator keyed off sha256(seed) gives cross-version,
// cross-platform stable output.
package deviceprofile

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Field18Width is the fixed character width of the CPU brand field ("18").
// The upstream SDK always reports the CPU brand right-padded to this width.
const Field18Width = 47

// Profile is the decoded 23-field device profile. Keys are the decimal field
// numbers "1".."23" as strings (matching the upstream wire format); values are
// always strings.
type Profile map[string]string

// Variant carries the per-channel constants that appear in (or alongside) the
// device profile. ChannelID/Product/Version/TMFURL are consumed by the targets
// API; ProcessExe and Version drive the profile fields "13" and "14".
type Variant struct {
	// Kind is the provider kind ("workbuddyai" or "workbuddy").
	Kind string
	// Variant is the SDK variant token ("overseas" / "domestic").
	Variant string
	// ChannelID is the TuringShield channel id.
	ChannelID int
	// Product is the upstream product name (e.g. "WorkBuddy AI").
	Product string
	// Version is the desktop app version (drives field "14").
	Version string
	// TMFURL is the anti-fraud backend base URL.
	TMFURL string
	// ProcessExe is the process executable token (drives field "13").
	ProcessExe string
	// Verified reports whether these constants have been confirmed against a
	// real upstream capture. CN (domestic) values are best-effort/unverified.
	Verified bool
}

// IntlVariant returns the WorkBuddy AI (international, overseas) variant.
// Values are taken verbatim from the reference manager tool and are verified.
func IntlVariant() Variant {
	return Variant{
		Kind:       "workbuddyai",
		Variant:    "overseas",
		ChannelID:  400111,
		Product:    "WorkBuddy AI",
		Version:    "5.12.5",
		TMFURL:     "https://www.turingfraud.net",
		ProcessExe: "file_WorkBuddyAI-app.exe",
		Verified:   true,
	}
}

// CNVariant returns the WorkBuddy (domestic) variant. The variant token
// "domestic" and channel id 109144 come from the spec; the executable token and
// version are BEST-EFFORT and unverified (no domestic capture is available).
// They are injectable so they can be corrected without touching call sites.
func CNVariant() Variant {
	return Variant{
		Kind:       "workbuddy",
		Variant:    "domestic",
		ChannelID:  109144,
		Product:    "WorkBuddy",
		Version:    "5.12.5", // shares the desktop build with the intl region
		TMFURL:     "https://www.turingfraud.net",
		ProcessExe: "file_WorkBuddy-app.exe", // UNVERIFIED: best-effort
		Verified:   false,
	}
}

// Variants returns both built-in variants in a stable order.
func Variants() []Variant { return []Variant{IntlVariant(), CNVariant()} }

// VariantByKind returns the built-in variant for a provider kind.
func VariantByKind(kind string) (Variant, bool) {
	for _, v := range Variants() {
		if v.Kind == kind {
			return v, true
		}
	}
	return Variant{}, false
}

// devicePreset is a self-consistent CPU/GPU/manufacturer combination. The CPU
// brand family, vendor, CPUID and GPUs are chosen together so the profile never
// reports contradictions such as "Intel brand with AMD vendor".
type devicePreset struct {
	Manufacturer string
	CPUBrand     string
	CPUVendor    string
	ProcessorID  string
	GPUs         [4]string
}

const (
	gpuRTX4070 = "NVIDIA GeForce RTX 4070 Laptop GPU-10DE-2860-3C9217AA-A1-8342470656"
	gpuRTX4060 = "NVIDIA GeForce RTX 4060 Laptop GPU-10DE-28E0-3C9217AA-A1-8342470656"
	gpuRTX3060 = "NVIDIA GeForce RTX 3060 Laptop GPU-10DE-2520-3C9217AA-A1-8342470656"
	gpuIntelXe = "Intel(R) Iris(R) Xe Graphics-8086-A7A0-3C9217AA-C2-536870912"
	gpuAMD780M = "AMD Radeon(TM) 780M-1002-15BF-3C9217AA-C2-536870912"
)

var presets = []devicePreset{
	{
		Manufacturer: "LENOVO",
		CPUBrand:     "13th Gen Intel(R) Core(TM) i7-13700H",
		CPUVendor:    "GenuineIntel",
		ProcessorID:  "BFEBFBFF000B06A2", // Raptor Lake-P / i7-13700H
		GPUs:         [4]string{gpuRTX4070, gpuIntelXe, gpuRTX4070, gpuIntelXe},
	},
	{
		Manufacturer: "LENOVO",
		CPUBrand:     "AMD Ryzen 7 7840H w/ Radeon 780M Graphics",
		CPUVendor:    "AuthenticAMD",
		ProcessorID:  "178BFBFF00A70F41", // Ryzen 7 7840H
		GPUs:         [4]string{gpuRTX4060, gpuAMD780M, gpuRTX4060, gpuRTX4060},
	},
	{
		Manufacturer: "DELL",
		CPUBrand:     "12th Gen Intel(R) Core(TM) i7-12700H",
		CPUVendor:    "GenuineIntel",
		ProcessorID:  "BFEBFBFF000906A3", // Alder Lake-P / i7-12700H
		GPUs:         [4]string{gpuRTX3060, gpuIntelXe, gpuRTX3060, gpuIntelXe},
	},
}

var resolutions = []string{"1920x1080", "2560x1440", "1920x1200"}

const alphaNum = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// Synthesize builds a fresh 23-field profile for the given seed and variant.
//
// Determinism contract: for identical (seed, variant, now) the returned profile
// is identical. Only fields "8" (boot time) and "16" (generation time) depend on
// now; every other field is a pure function of seed+variant. Callers should
// persist the result once (see storage layer) and only refresh field "16" via
// Refresh on later handoffs.
func Synthesize(seed string, v Variant, now time.Time) Profile {
	r := newRNG(seed)
	nowMs := now.UnixMilli()

	// Draw order is fixed; do not reorder without updating determinism tests.
	uptimeHours := r.intRange(4, 72)
	preset := presets[r.intn(len(presets))]
	host4 := r.chars(4)
	suffix4 := r.chars(4)
	serial := r.intRange(10_000_000, 99_999_999)
	ipList := r.ipList()
	resolution := resolutions[r.intn(len(resolutions))]

	bootMs := nowMs - int64(uptimeHours)*3600*1000

	p := Profile{
		"1":  "PC-" + host4,
		"2":  suffix4,
		"3":  "2",
		"5":  "10.0.26200",
		"7":  "UTC+8",
		"8":  strconv.FormatInt(bootMs, 10),
		"9":  strconv.Itoa(serial),
		"10": "en-US,zh-Hans-CN",
		"12": ipList,
		"13": v.ProcessExe,
		"14": "file_" + v.Version,
		"15": resolution,
		"16": strconv.FormatInt(nowMs, 10),
		"17": preset.ProcessorID,
		"18": padBrand(preset.CPUBrand),
		"19": preset.CPUVendor,
		"20": "9",
		"21": "34404",
		"22": preset.Manufacturer,
		"23": strings.Join(preset.GPUs[:], ":"),
	}
	return p
}

// Refresh returns a copy of p with only the volatile generation timestamp
// (field "16") updated to now. All other fields (including boot time "8" and
// the CPU brand "18") are copied verbatim so the upstream continues to see the
// same machine; persisted profiles are already finalized/padded.
func Refresh(p Profile, now time.Time) Profile {
	out := make(Profile, len(p))
	for k, val := range p {
		out[k] = val
	}
	out["16"] = strconv.FormatInt(now.UnixMilli(), 10)
	return out
}

// Finalize serializes p into the compact, key-sorted JSON the SDK expects, with
// the CPU brand field normalized to the fixed width. Map keys are sorted
// lexicographically by encoding/json, matching the reference implementation.
func Finalize(p Profile) string {
	cp := make(Profile, len(p))
	for k, val := range p {
		cp[k] = val
	}
	cp["18"] = padBrand(cp["18"])
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	// Map values are all strings, so Encode cannot fail.
	_ = enc.Encode(cp)
	return strings.TrimRight(buf.String(), "\n")
}

// Parse decodes a finalized profile and validates its schema.
func Parse(data []byte) (Profile, error) {
	var p Profile
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("deviceprofile: parse: %w", err)
	}
	if err := Validate(p); err != nil {
		return nil, err
	}
	return p, nil
}

// requiredFields is the exact set of keys the reference SDK profile emits.
// Fields 4, 6 and 11 are intentionally absent upstream; we do not fabricate them.
var requiredFields = []string{
	"1", "2", "3", "5", "7", "8", "9", "10", "12", "13",
	"14", "15", "16", "17", "18", "19", "20", "21", "22", "23",
}

// Validate checks that p contains all required fields with the expected shapes.
func Validate(p Profile) error {
	for _, key := range requiredFields {
		if _, ok := p[key]; !ok {
			return fmt.Errorf("deviceprofile: missing field %q", key)
		}
	}
	if len(p["1"]) != 7 || !strings.HasPrefix(p["1"], "PC-") {
		return fmt.Errorf("deviceprofile: field 1 must be PC-xxxx, got %q", p["1"])
	}
	if len(p["2"]) != 4 {
		return fmt.Errorf("deviceprofile: field 2 must be 4 chars, got %q", p["2"])
	}
	if p["3"] != "2" {
		return fmt.Errorf("deviceprofile: field 3 must be \"2\", got %q", p["3"])
	}
	if len(p["18"]) != Field18Width {
		return fmt.Errorf("deviceprofile: field 18 must be %d chars, got %d", Field18Width, len(p["18"]))
	}
	if p["19"] != "GenuineIntel" && p["19"] != "AuthenticAMD" {
		return fmt.Errorf("deviceprofile: field 19 must be a known CPU vendor, got %q", p["19"])
	}
	if len(p["17"]) != 16 || !isHex(p["17"]) {
		return fmt.Errorf("deviceprofile: field 17 must be a 16-hex CPUID, got %q", p["17"])
	}
	if !strings.HasPrefix(p["13"], "file_") {
		return fmt.Errorf("deviceprofile: field 13 must start with file_, got %q", p["13"])
	}
	if !strings.HasPrefix(p["14"], "file_") {
		return fmt.Errorf("deviceprofile: field 14 must start with file_, got %q", p["14"])
	}
	gpus := strings.Split(p["23"], ":")
	if len(gpus) != 4 {
		return fmt.Errorf("deviceprofile: field 23 must join 4 GPUs with ':', got %d parts", len(gpus))
	}
	for _, g := range gpus {
		if g == "" {
			return fmt.Errorf("deviceprofile: field 23 has an empty GPU segment")
		}
	}
	for _, k := range []string{"8", "9", "16"} {
		if _, err := strconv.ParseInt(p[k], 10, 64); err != nil {
			return fmt.Errorf("deviceprofile: field %s must be numeric, got %q", k, p[k])
		}
	}
	return nil
}

// isHex reports whether s consists solely of hexadecimal digits.
func isHex(s string) bool {
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// padBrand right-pads a CPU brand string with spaces to the fixed field width.
func padBrand(brand string) string {
	brand = strings.TrimRight(brand, " ")
	if len(brand) >= Field18Width {
		return brand
	}
	return brand + strings.Repeat(" ", Field18Width-len(brand))
}

// rng is a small deterministic splitmix64 generator seeded from sha256(seed).
// It avoids any dependency on the standard library's random implementation so
// output is stable across Go versions and platforms.
type rng struct{ state uint64 }

func newRNG(seed string) *rng {
	h := sha256.Sum256([]byte(seed))
	// Fold all 32 bytes so distinct seeds are far less likely to collide via a
	// shared 8-byte prefix.
	s := binary.BigEndian.Uint64(h[0:8]) ^ binary.BigEndian.Uint64(h[8:16]) ^
		binary.BigEndian.Uint64(h[16:24]) ^ binary.BigEndian.Uint64(h[24:32])
	if s == 0 {
		s = 0x9e3779b97f4a7c15
	}
	return &rng{state: s}
}

func (r *rng) next() uint64 {
	r.state += 0x9e3779b97f4a7c15
	z := r.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// intn returns a value in [0, n).
func (r *rng) intn(n int) int {
	return int(r.next() % uint64(n))
}

// intRange returns a value in [lo, hi].
func (r *rng) intRange(lo, hi int) int {
	return lo + r.intn(hi-lo+1)
}

func (r *rng) chars(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteByte(alphaNum[r.intn(len(alphaNum))])
	}
	return b.String()
}

func (r *rng) ipList() string {
	parts := make([]string, 0, 10)
	for i := 0; i < 3; i++ {
		parts = append(parts, fmt.Sprintf("192.168.1.%d", r.intRange(100, 250)))
	}
	parts = append(parts, fmt.Sprintf("192.168.137.%d", r.intRange(10, 99)))
	for i := 0; i < 2; i++ {
		parts = append(parts, fmt.Sprintf("10.80.0.%d", r.intRange(10, 99)))
	}
	for i := 0; i < 2; i++ {
		parts = append(parts, fmt.Sprintf("172.16.0.%d", r.intRange(10, 99)))
	}
	for i := 0; i < 2; i++ {
		parts = append(parts, fmt.Sprintf("192.168.124.%d", r.intRange(100, 250)))
	}
	return strings.Join(parts, ",")
}
