package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLILocalePriorityAndText(t *testing.T) {
	t.Cleanup(func() {
		setCLILocale("")
	})
	setCLILocale("")
	t.Setenv("BABEL_LANG", "")
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_MESSAGES", "")
	t.Setenv("LANG", "")

	if got := currentCLILocale(); got != localeEN {
		t.Fatalf("default locale = %q; want %q", got, localeEN)
	}
	if got := cliText("中文", "English"); got != "English" {
		t.Fatalf("cliText default = %q; want English", got)
	}

	// LANG prefix zh enables Chinese.
	t.Setenv("LANG", "zh_CN.UTF-8")
	if got := currentCLILocale(); got != localeZH {
		t.Fatalf("LANG=zh_CN.UTF-8 locale = %q; want %q", got, localeZH)
	}
	if got := cliText("中文", "English"); got != "中文" {
		t.Fatalf("cliText zh = %q; want 中文", got)
	}

	// LC_ALL overrides LANG (POSIX precedence).
	t.Setenv("LC_ALL", "en_US.UTF-8")
	if got := currentCLILocale(); got != localeEN {
		t.Fatalf("LC_ALL=en_US.UTF-8 should override LANG=zh_CN.UTF-8, got %q", got)
	}

	// LC_MESSAGES takes effect when LC_ALL is unset.
	t.Setenv("LC_ALL", "")
	t.Setenv("LANG", "en_US.UTF-8")
	t.Setenv("LC_MESSAGES", "zh_TW.UTF-8")
	if got := currentCLILocale(); got != localeZH {
		t.Fatalf("LC_MESSAGES=zh_TW.UTF-8 locale = %q; want %q", got, localeZH)
	}

	// BABEL_LANG overrides LC_ALL / LC_MESSAGES / LANG.
	t.Setenv("LC_ALL", "zh_CN.UTF-8")
	t.Setenv("BABEL_LANG", "en")
	if got := currentCLILocale(); got != localeEN {
		t.Fatalf("BABEL_LANG=en should override LC_ALL=zh_CN.UTF-8, got %q", got)
	}
	t.Setenv("BABEL_LANG", "zh-CN")
	if got := currentCLILocale(); got != localeZH {
		t.Fatalf("BABEL_LANG=zh-CN locale = %q; want %q", got, localeZH)
	}

	// Explicit setCLILocale override wins over BABEL_LANG and resets cleanly with "".
	setCLILocale("en")
	if got := currentCLILocale(); got != localeEN {
		t.Fatalf("setCLILocale(en) = %q; want %q", got, localeEN)
	}
	setCLILocale("zh-CN")
	if got := currentCLILocale(); got != localeZH {
		t.Fatalf("setCLILocale(zh-CN) = %q; want %q", got, localeZH)
	}
	t.Setenv("BABEL_LANG", "en")
	setCLILocale("")
	if got := currentCLILocale(); got != localeEN {
		t.Fatalf("after setCLILocale(\"\") reset, locale = %q; want %q", got, localeEN)
	}
}

func TestCLITerminalDetectionHelpers(t *testing.T) {
	if isTerminalFile(nil) {
		t.Fatal("isTerminalFile(nil) = true; want false")
	}
	tmpPath := filepath.Join(t.TempDir(), "regular.txt")
	f, err := os.Create(tmpPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	if isTerminalFile(f) {
		t.Fatal("regular file reported as terminal")
	}
	if isTerminalWriter(f) {
		t.Fatal("regular file writer reported as terminal")
	}
	if isTerminalReader(f) {
		t.Fatal("regular file reader reported as terminal")
	}
	if isTerminalWriter(&bytes.Buffer{}) {
		t.Fatal("bytes.Buffer reported as terminal writer")
	}
	if isTerminalReader(strings.NewReader("abc")) {
		t.Fatal("strings.Reader reported as terminal reader")
	}
}

func TestCLIColorPriorityAndGlyphFallback(t *testing.T) {
	t.Cleanup(func() {
		setCLIColorMode("")
	})
	setCLIColorMode("")
	t.Setenv("NO_COLOR", "")
	t.Setenv("FORCE_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("BABEL_ASCII", "")

	// Auto mode: TTY + non-dumb TERM => color enabled; non-TTY => disabled.
	if !resolveColorEnabled(true) {
		t.Fatal("expected color enabled for TTY with TERM=xterm-256color")
	}
	if resolveColorEnabled(false) {
		t.Fatal("expected color disabled for non-TTY without FORCE_COLOR")
	}

	// TERM=dumb disables color & unicode even on TTY.
	t.Setenv("TERM", "dumb")
	if resolveColorEnabled(true) {
		t.Fatal("expected TERM=dumb to disable color")
	}
	if resolveUnicodeGlyphs(true) {
		t.Fatal("expected TERM=dumb to force ASCII glyphs")
	}
	t.Setenv("TERM", "xterm-256color")

	// FORCE_COLOR enables color on non-TTY.
	t.Setenv("FORCE_COLOR", "1")
	if !resolveColorEnabled(false) {
		t.Fatal("expected FORCE_COLOR=1 to enable color on non-TTY")
	}

	// NO_COLOR beats FORCE_COLOR.
	t.Setenv("NO_COLOR", "1")
	if resolveColorEnabled(true) || resolveColorEnabled(false) {
		t.Fatal("expected NO_COLOR to override FORCE_COLOR and TTY")
	}

	// --color (setCLIColorMode("always")) beats NO_COLOR.
	setCLIColorMode("always")
	if !resolveColorEnabled(false) {
		t.Fatal("expected setCLIColorMode(always) to override NO_COLOR")
	}

	// --no-color (setCLIColorMode("never")) beats FORCE_COLOR and TTY.
	t.Setenv("NO_COLOR", "")
	t.Setenv("FORCE_COLOR", "1")
	setCLIColorMode("never")
	if resolveColorEnabled(true) || resolveColorEnabled(false) {
		t.Fatal("expected setCLIColorMode(never) to disable color unconditionally")
	}

	// Glyph fallback rules: TTY -> Unicode; non-TTY / BABEL_ASCII=1 -> ASCII.
	if !resolveUnicodeGlyphs(true) {
		t.Fatal("expected Unicode glyphs on UTF-8 TTY")
	}
	if resolveUnicodeGlyphs(false) {
		t.Fatal("expected ASCII glyphs on non-TTY")
	}
	t.Setenv("BABEL_ASCII", "1")
	if resolveUnicodeGlyphs(true) {
		t.Fatal("expected BABEL_ASCII=1 to force ASCII glyphs even on TTY")
	}
}

func TestCLIUIRenderingASCIIAndUnicodeAndColor(t *testing.T) {
	t.Cleanup(func() {
		setCLIColorMode("")
	})
	setCLIColorMode("never")
	t.Setenv("NO_COLOR", "")
	t.Setenv("FORCE_COLOR", "")
	t.Setenv("BABEL_ASCII", "")
	t.Setenv("TERM", "xterm-256color")

	// Non-TTY buffer: ASCII glyphs, no ANSI escape sequences, StepErr routes to errOut.
	var out, errOut bytes.Buffer
	ui := newCLIUI(&out, &errOut)
	if ui.IsTTY() {
		t.Fatal("buffer UI should not report IsTTY=true")
	}
	if ui.ColorEnabled() {
		t.Fatal("expected ColorEnabled=false under never mode")
	}

	ui.Intro("Babel Init")
	ui.Step("Checking config")
	ui.StepDone("Config saved")
	ui.StepWarn("No compiler key")
	ui.StepErr("Invalid URL")
	ui.Info("Port 8080")
	ui.Note("Next", "babel serve\nbabel wrap -- claude")
	ui.Outro("Done")

	gotOut := out.String()
	gotErr := errOut.String()
	if strings.Contains(gotOut, "\033[") || strings.Contains(gotErr, "\033[") {
		t.Fatalf("unexpected ANSI escape code when color disabled:\nout=%q\nerr=%q", gotOut, gotErr)
	}
	for _, want := range []string{"+  Babel Init", "*  Checking config", "OK Config saved", "!  No compiler key", "-  Port 8080", "|  Next", "|    babel serve", "+  Done"} {
		if !strings.Contains(gotOut, want) {
			t.Fatalf("ASCII output missing %q:\n%s", want, gotOut)
		}
	}
	if !strings.Contains(gotErr, "X  Invalid URL") {
		t.Fatalf("StepErr output missing expected ASCII error on errOut:\n%s", gotErr)
	}

	// Color enabled + Unicode TTY layout.
	setCLIColorMode("always")
	out.Reset()
	errOut.Reset()
	ttyUI := &cliUI{
		out:     &out,
		errOut:  &errOut,
		isTTY:   true,
		color:   true,
		unicode: true,
		glyphs:  unicodeGlyphs,
	}
	if !ttyUI.IsTTY() || !ttyUI.ColorEnabled() {
		t.Fatal("expected ttyUI IsTTY and ColorEnabled true")
	}
	if ttyUI.Green("ok") != "\033[32mok\033[0m" ||
		ttyUI.Yellow("w") != "\033[33mw\033[0m" ||
		ttyUI.Red("e") != "\033[31me\033[0m" ||
		ttyUI.Cyan("c") != "\033[36mc\033[0m" ||
		ttyUI.Dim("d") != "\033[2md\033[0m" ||
		ttyUI.Bold("b") != "\033[1mb\033[0m" ||
		ttyUI.Green("") != "" {
		t.Fatal("ANSI color helper output mismatch")
	}

	ttyUI.Intro("Babel")
	ttyUI.Step("Probing")
	ttyUI.StepDone("Ready")
	ttyUI.StepWarn("Drift")
	ttyUI.StepErr("Failed")
	ttyUI.Info("Hint")
	ttyUI.Note("Commands", "babel serve")
	ttyUI.Outro("All set")

	for _, glyph := range []string{"┌", "◆", "✓", "▲", "●", "│", "└"} {
		if !strings.Contains(out.String(), glyph) {
			t.Fatalf("Unicode TTY output missing glyph %q:\n%s", glyph, out.String())
		}
	}
	if !strings.Contains(errOut.String(), "✗") {
		t.Fatalf("Unicode TTY StepErr missing ✗ glyph:\n%s", errOut.String())
	}
}
