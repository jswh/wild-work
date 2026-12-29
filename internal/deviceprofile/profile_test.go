package deviceprofile

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func fixedNow() time.Time { return time.UnixMilli(1_700_000_000_000) }

// TestSynthesizeDeterministic asserts identical inputs yield identical profiles.
func TestSynthesizeDeterministic(t *testing.T) {
	now := fixedNow()
	a := Synthesize("account-seed-1", IntlVariant(), now)
	b := Synthesize("account-seed-1", IntlVariant(), now)
	if len(a) != len(b) {
		t.Fatalf("length mismatch: %d vs %d", len(a), len(b))
	}
	for k, v := range a {
		if b[k] != v {
			t.Fatalf("field %q differs for same seed: %q vs %q", k, v, b[k])
		}
	}
}

// TestSynthesizeDifferentSeedsDiffer asserts distinct seeds produce distinct
// identities (at least the seed-derived random fields differ).
func TestSynthesizeDifferentSeedsDiffer(t *testing.T) {
	now := fixedNow()
	a := Synthesize("seed-alpha", IntlVariant(), now)
	b := Synthesize("seed-beta", IntlVariant(), now)
	diff := diffFields(a, b)
	if !diff["1"] || !diff["2"] {
		t.Fatalf("expected hostname (1) and suffix (2) to differ across seeds; diff=%v", keysOf(diff))
	}
}

// TestOnlyTimeFieldsDependOnNow asserts that when only `now` changes, only
// fields "8" (boot) and "16" (generation) move; the machine identity is frozen.
func TestOnlyTimeFieldsDependOnNow(t *testing.T) {
	now1 := fixedNow()
	now2 := now1.Add(time.Hour)
	a := Synthesize("seed-x", IntlVariant(), now1)
	b := Synthesize("seed-x", IntlVariant(), now2)
	diff := diffFields(a, b)
	if len(diff) != 2 || !diff["8"] || !diff["16"] {
		t.Fatalf("only fields 8 and 16 may depend on now; diff=%v", keysOf(diff))
	}
}

// TestRefreshOnlyChangesField16 asserts the handoff refresh touches only "16",
// returns an independent copy, and never normalizes other fields (e.g. 18).
func TestRefreshOnlyChangesField16(t *testing.T) {
	base := Synthesize("seed-y", IntlVariant(), fixedNow())
	refreshed := Refresh(base, fixedNow().Add(10*time.Minute))
	diff := diffFields(base, refreshed)
	if len(diff) != 1 || !diff["16"] {
		t.Fatalf("refresh must only change field 16; diff=%v", keysOf(diff))
	}
	if refreshed["16"] != "1700000600000" {
		t.Fatalf("field 16 not updated: %q", refreshed["16"])
	}
	// Mutating the returned copy must not affect the original.
	refreshed["18"] = "MUTATED"
	if base["18"] == "MUTATED" {
		t.Fatalf("Refresh must return an independent copy")
	}
	// Refresh must not re-pad an unpadded field 18 (only field 16 may change).
	p := Synthesize("seed-z", IntlVariant(), fixedNow())
	p["18"] = "ShortBrand"
	r := Refresh(p, fixedNow().Add(time.Minute))
	if r["18"] != "ShortBrand" {
		t.Fatalf("Refresh must not normalize field 18: %q", r["18"])
	}
	if d := diffFields(p, r); len(d) != 1 || !d["16"] {
		t.Fatalf("Refresh must only change field 16 even with unpadded 18; diff=%v", keysOf(d))
	}
}

// TestSchemaForVariants validates the field shapes for both variants.
func TestSchemaForVariants(t *testing.T) {
	now := fixedNow()
	for _, v := range Variants() {
		p := Synthesize("seed-schema-"+v.Kind, v, now)
		if err := Validate(p); err != nil {
			t.Fatalf("%s: Validate: %v", v.Kind, err)
		}
		if len(p["18"]) != Field18Width {
			t.Fatalf("%s: field 18 len = %d", v.Kind, len(p["18"]))
		}
		if !strings.HasPrefix(p["1"], "PC-") || len(p["1"]) != 7 {
			t.Fatalf("%s: field 1 = %q", v.Kind, p["1"])
		}
		if n := len(strings.Split(p["23"], ":")); n != 4 {
			t.Fatalf("%s: field 23 has %d GPU parts", v.Kind, n)
		}
	}
}

// TestVariantInjection asserts variant-driven fields can be injected. Default
// INTL vs CN differ only in field 13 (process exe) because both regions share
// the same desktop version; a custom variant can override both 13 and 14.
func TestVariantInjection(t *testing.T) {
	now := fixedNow()
	intl := Synthesize("shared-seed", IntlVariant(), now)
	cn := Synthesize("shared-seed", CNVariant(), now)
	// Default: only the process exe (13) differs; version (14) is shared.
	if diff := diffFields(intl, cn); len(diff) != 1 || !diff["13"] {
		t.Fatalf("default variants should differ only in field 13; diff=%v", keysOf(diff))
	}

	// A custom variant proves both process exe and version are injectable.
	custom := CNVariant()
	custom.Version = "9.9.9"
	custom.ProcessExe = "file_Custom-app.exe"
	pc := Synthesize("shared-seed", custom, now)
	if pc["13"] != "file_Custom-app.exe" || pc["14"] != "file_9.9.9" {
		t.Fatalf("injected fields not honored: 13=%q 14=%q", pc["13"], pc["14"])
	}
	if diff := diffFields(intl, pc); len(diff) != 2 || !diff["13"] || !diff["14"] {
		t.Fatalf("custom variant should change only 13 and 14; diff=%v", keysOf(diff))
	}
}

// TestFinalizeSortedCompactAndRoundTrip checks JSON shape and round-trip.
func TestFinalizeSortedCompactAndRoundTrip(t *testing.T) {
	p := Synthesize("seed-finalize", IntlVariant(), fixedNow())
	out := Finalize(p)
	if strings.Contains(out, "\n") || strings.Contains(out, `": `) || strings.Contains(out, `, "`) {
		t.Fatalf("finalize must be compact (no separators/newlines): %q", out)
	}
	// encoding/json sorts map keys lexicographically: "10" precedes "2".
	if strings.Index(out, `"10":`) > strings.Index(out, `"2":`) {
		t.Fatalf("keys not lexicographically sorted: %q", out)
	}
	back, err := Parse([]byte(out))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	for k, v := range p {
		if back[k] != v {
			t.Fatalf("round-trip field %q: %q vs %q", k, v, back[k])
		}
	}
	var generic map[string]any
	if err := json.Unmarshal([]byte(out), &generic); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
}

// TestPresetsSelfConsistent guards the CPU/GPU/manufacturer coherence invariant.
func TestPresetsSelfConsistent(t *testing.T) {
	if len(presets) != 3 {
		t.Fatalf("expected 3 presets, got %d", len(presets))
	}
	for i, pst := range presets {
		wantVendor := "GenuineIntel"
		if strings.Contains(pst.CPUBrand, "AMD") {
			wantVendor = "AuthenticAMD"
		}
		if pst.CPUVendor != wantVendor {
			t.Fatalf("preset %d: brand %q but vendor %q", i, pst.CPUBrand, pst.CPUVendor)
		}
		if pst.Manufacturer == "" || len(pst.ProcessorID) != 16 {
			t.Fatalf("preset %d: incomplete: %+v", i, pst)
		}
	}
}

// TestIPListFormat checks field "12" is a comma-joined list of private IPv4s.
func TestIPListFormat(t *testing.T) {
	p := Synthesize("seed-ip", IntlVariant(), fixedNow())
	parts := strings.Split(p["12"], ",")
	if len(parts) != 10 {
		t.Fatalf("expected 10 IP entries, got %d: %q", len(parts), p["12"])
	}
	for _, ip := range parts {
		if strings.Count(ip, ".") != 3 {
			t.Fatalf("bad ip entry %q", ip)
		}
	}
}

// TestValidateRejectsMissing confirms Validate catches an incomplete profile.
func TestValidateRejectsMissing(t *testing.T) {
	p := Synthesize("seed-v", IntlVariant(), fixedNow())
	delete(p, "18")
	if err := Validate(p); err == nil {
		t.Fatalf("expected error for missing field 18")
	}
}

func diffFields(a, b Profile) map[string]bool {
	diff := map[string]bool{}
	for k, v := range a {
		if b[k] != v {
			diff[k] = true
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			diff[k] = true
		}
	}
	return diff
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
