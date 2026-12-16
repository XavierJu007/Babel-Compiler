package main

import (
	"os"
	"strings"
	"sync"
)

type cliLocale string

const (
	localeZH cliLocale = "zh"
	localeEN cliLocale = "en"
)

var (
	cliLocaleMu       sync.RWMutex
	cliLocaleOverride cliLocale
)

// setCLILocale sets an explicit CLI locale override ("zh", "zh-CN", "en", or "" to reset).
func setCLILocale(lang string) {
	trimmed := strings.ToLower(strings.TrimSpace(lang))
	cliLocaleMu.Lock()
	defer cliLocaleMu.Unlock()
	switch {
	case trimmed == "":
		cliLocaleOverride = ""
	case strings.HasPrefix(trimmed, "zh"):
		cliLocaleOverride = localeZH
	case strings.HasPrefix(trimmed, "en"):
		cliLocaleOverride = localeEN
	default:
		cliLocaleOverride = localeEN
	}
}

func currentCLILocaleOverride() cliLocale {
	cliLocaleMu.RLock()
	defer cliLocaleMu.RUnlock()
	return cliLocaleOverride
}

// currentCLILocale resolves the effective CLI language.
// Priority: explicit setCLILocale override > BABEL_LANG env > LC_ALL/LC_MESSAGES/LANG prefix "zh" => localeZH, else localeEN.
func currentCLILocale() cliLocale {
	cliLocaleMu.RLock()
	override := cliLocaleOverride
	cliLocaleMu.RUnlock()
	if override != "" {
		return override
	}
	if v := strings.TrimSpace(os.Getenv("BABEL_LANG")); v != "" {
		if strings.HasPrefix(strings.ToLower(v), "zh") {
			return localeZH
		}
		return localeEN
	}
	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			if strings.HasPrefix(strings.ToLower(v), "zh") {
				return localeZH
			}
			return localeEN
		}
	}
	return localeEN
}

// cliText returns zh when currentCLILocale() == localeZH, otherwise en.
func cliText(zh, en string) string {
	if currentCLILocale() == localeZH {
		return zh
	}
	return en
}
