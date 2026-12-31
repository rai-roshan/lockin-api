package focus

import "testing"

func TestCategoryKey(t *testing.T) {
	for name, want := range map[string]string{
		"Deep Work":            "deep_work",
		"  deep \u00a0  WORK ": "deep_work",
		"deep_work":            "deep_work",
		"Deep-Work":            "deep-work",
		"🏃 Run":                "🏃_run",
		"ДИЗАЙН код":           "дизайн_код",
		"読書\u3000時間":           "読書_時間",
		"CAFÉ":                 "café",
		"Cafe\u0301":           "café",
	} {
		if got := CategoryKey(name); got != want {
			t.Errorf("CategoryKey(%q) = %q, want %q", name, got, want)
		}
	}
}
