package gen

import (
	"os"
	"strings"
)

type language string

func (l language) text(en, zh string) string {
	if l == "zh" {
		return zh
	}
	return en
}

func detectLanguage(preferred string, getenv func(string) string) language {
	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if preferred != "" {
			break
		}
		preferred = getenv(key)
	}
	tag := strings.ToLower(strings.TrimSpace(preferred))
	if i := strings.IndexAny(tag, "-_.@"); i >= 0 {
		tag = tag[:i]
	}
	if tag == "zh" {
		return "zh"
	}
	return "en"
}

func systemLanguage() language {
	return detectLanguage(preferredLanguage(), os.Getenv)
}
