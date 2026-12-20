package gen

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

func preferredLanguage() string {
	// 只读取首选语言列表，避免默认英文终端覆盖系统中文偏好。
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/defaults", "read", "-g", "AppleLanguages").Output()
	if err != nil {
		return ""
	}
	return firstLanguage(string(out))
}

func firstLanguage(list string) string {
	first, _, _ := strings.Cut(list, ",")
	return strings.Trim(first, "() \t\r\n\"")
}
