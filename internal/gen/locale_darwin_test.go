package gen

import "testing"

func TestFirstLanguage(t *testing.T) {
	for list, want := range map[string]string{
		"(\n    \"zh-Hant-TW\",\n    \"en-US\"\n)\n": "zh-Hant-TW",
		"(\n    \"en-US\"\n)\n":                      "en-US",
		"()":                                         "",
	} {
		if got := firstLanguage(list); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
