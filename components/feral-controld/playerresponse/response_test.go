package playerresponse

import "testing"

// OK is the predicate deciding whether the boot player recovery stops at a
// gentle in-app refresh or escalates to a destructive Page.reload, so every
// real reply shape the player produces is pinned here.
func TestOK(t *testing.T) {
	cases := []struct {
		name   string
		result interface{}
		want   bool
	}{
		{"wrapped ok true", map[string]interface{}{"message": map[string]interface{}{"ok": true}}, true},
		{"wrapped ok false", map[string]interface{}{"message": map[string]interface{}{"ok": false}}, false},
		{"wrapped refusal with error", map[string]interface{}{"message": map[string]interface{}{"ok": false, "error": "No active artwork to refresh"}}, false},
		{"wrapped missing ok", map[string]interface{}{"message": map[string]interface{}{}}, false},
		{"wrapped ok wrong type", map[string]interface{}{"message": map[string]interface{}{"ok": "true"}}, false},
		{"top-level ok true", map[string]interface{}{"ok": true}, true},
		{"top-level ok false", map[string]interface{}{"ok": false}, false},
		{"message not a map falls back to top-level", map[string]interface{}{"message": "done", "ok": true}, true},
		{"nil result", nil, false},
		{"non-map result", "ok", false},
		{"empty map", map[string]interface{}{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := OK(tc.result); got != tc.want {
				t.Fatalf("OK(%#v) = %v, want %v", tc.result, got, tc.want)
			}
		})
	}
}

func TestRuntime(t *testing.T) {
	cases := []struct {
		name       string
		result     interface{}
		instance   string
		generation uint64
		ok         bool
	}{
		{"native reply", map[string]interface{}{"message": map[string]interface{}{"ok": true, "runtime": map[string]interface{}{"instance": "h", "generation": uint64(3)}}}, "h", 3, true},
		{"decoded JSON", map[string]interface{}{"message": map[string]interface{}{"runtime": map[string]interface{}{"instance": "h", "generation": float64(9)}}}, "h", 9, true},
		{"no runtime", map[string]interface{}{"message": map[string]interface{}{"ok": true}}, "", 0, false},
		{"no instance", map[string]interface{}{"message": map[string]interface{}{"runtime": map[string]interface{}{"generation": uint64(3)}}}, "", 3, false},
		{"zero generation", map[string]interface{}{"message": map[string]interface{}{"runtime": map[string]interface{}{"instance": "h", "generation": uint64(0)}}}, "h", 0, false},
		{"fractional generation", map[string]interface{}{"message": map[string]interface{}{"runtime": map[string]interface{}{"instance": "h", "generation": 1.5}}}, "h", 0, false},
		{"not a map", "x", "", 0, false},
	}
	for _, c := range cases {
		instance, generation, ok := Runtime(c.result)
		if instance != c.instance || generation != c.generation || ok != c.ok {
			t.Errorf("%s: got (%q, %d, %v), want (%q, %d, %v)", c.name, instance, generation, ok, c.instance, c.generation, c.ok)
		}
	}
}
