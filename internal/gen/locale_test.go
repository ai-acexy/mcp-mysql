package gen

import "testing"

func TestDetectLanguage(t *testing.T) {
	for _, tc := range []struct {
		preferred, all, messages, lang string
		want                           language
	}{
		{"zh-Hant-HK", "C", "", "", "zh"},
		{"zh-TW", "", "", "", "zh"},
		{"zh-Hans", "", "", "", "zh"},
		{"en-HK", "", "", "zh", "en"},
		{"", "zh_CN.UTF-8", "en", "en", "zh"},
		{"", "C", "zh", "zh", "en"},
		{"", "", "zh_TW.UTF-8", "en", "zh"},
		{"", "", "", "zh-SG", "zh"},
		{"", "", "", "ZH-MO", "zh"},
		{"", "", "", "ja-JP", "en"},
		{"", "", "", "", "en"},
	} {
		env := map[string]string{"LC_ALL": tc.all, "LC_MESSAGES": tc.messages, "LANG": tc.lang}
		if got := detectLanguage(tc.preferred, func(k string) string { return env[k] }); got != tc.want {
			t.Errorf("%+v: %s", tc, got)
		}
	}
}
