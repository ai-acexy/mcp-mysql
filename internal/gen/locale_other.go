//go:build !darwin && !windows

package gen

func preferredLanguage() string { return "" }
