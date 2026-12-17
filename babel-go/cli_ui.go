package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

var (
	cliColorMu   sync.RWMutex
	cliColorMode string // "", "always", "never"
)

// setCLIColorMode overrides terminal color detection: "" (auto), "always", or "never".
func setCLIColorMode(mode string) {
	trimmed := strings.ToLower(strings.TrimSpace(mode))
	cliColorMu.Lock()
	defer cliColorMu.Unlock()
	switch trimmed {
	case "always":
		cliColorMode = "always"
	case "never":
		cliColorMode = "never"
	default:
		cliColorMode = ""
	}
}

func currentCLIColorMode() string {
	cliColorMu.RLock()
	defer cliColorMu.RUnlock()
	return cliColorMode
}

// isTerminalFile returns true when f refers to an interactive character device (TTY).
func isTerminalFile(f *os.File) bool {
	if f == nil {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	if (info.Mode() & os.ModeCharDevice) == 0 {
		return false
	}
	if devNull, err := os.Stat(os.DevNull); err == nil && os.SameFile(info, devNull) {
		return false
	}
	return true
}

// isTerminalWriter returns true when w is backed by a TTY *os.File.
func isTerminalWriter(w io.Writer) bool {
	if f, ok := w.(*os.File); ok {
		return isTerminalFile(f)
	}
	return false
}

// isTerminalReader returns true when r is backed by a TTY *os.File.
func isTerminalReader(r io.Reader) bool {
	if f, ok := r.(*os.File); ok {
		return isTerminalFile(f)
	}
	return false
}

func resolveColorEnabled(isTTY bool) bool {
	switch currentCLIColorMode() {
	case "never":
		return false
	case "always":
		return true
	}
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	if fc := strings.TrimSpace(os.Getenv("FORCE_COLOR")); fc != "" {
		if fc == "0" || strings.EqualFold(fc, "false") {
			return false
		}
		return true
	}
	if !isTTY {
		return false
	}
	return !strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb")
}

func resolveUnicodeGlyphs(isTTY bool) bool {
	if v := strings.TrimSpace(os.Getenv("BABEL_ASCII")); v == "1" || strings.EqualFold(v, "true") {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
		return false
	}
	return isTTY
}

type cliGlyphSet struct {
	top  string
	bar  string
	step string
	done string
	warn string
	err  string
	info string
	end  string
}

var (
	unicodeGlyphs = cliGlyphSet{
		top:  "┌",
		bar:  "│",
		step: "◆",
		done: "✓",
		warn: "▲",
		err:  "✗",
		info: "●",
		end:  "└",
	}
	asciiGlyphs = cliGlyphSet{
		top:  "+",
		bar:  "|",
		step: "*",
		done: "OK",
		warn: "!",
		err:  "X",
		info: "-",
		end:  "+",
	}
)

type cliUI struct {
	out     io.Writer
	errOut  io.Writer
	isTTY   bool
	color   bool
	unicode bool
	glyphs  cliGlyphSet
}

// newCLIUI creates a terminal-aware UI helper writing standard output to out and error output to errOut.
func newCLIUI(out, errOut io.Writer) *cliUI {
	if out == nil {
		out = os.Stdout
	}
	if errOut == nil {
		errOut = out
	}
	isTTY := isTerminalWriter(out)
	color := resolveColorEnabled(isTTY)
	unicode := resolveUnicodeGlyphs(isTTY)
	glyphs := asciiGlyphs
	if unicode {
		glyphs = unicodeGlyphs
	}
	return &cliUI{
		out:     out,
		errOut:  errOut,
		isTTY:   isTTY,
		color:   color,
		unicode: unicode,
		glyphs:  glyphs,
	}
}

func (u *cliUI) IsTTY() bool {
	if u == nil {
		return false
	}
	return u.isTTY
}

func (u *cliUI) ColorEnabled() bool {
	if u == nil {
		return false
	}
	return u.color
}

func (u *cliUI) wrapANSI(code, s string) string {
	if u == nil || !u.color || s == "" {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}

func (u *cliUI) Green(s string) string  { return u.wrapANSI("32", s) }
func (u *cliUI) Yellow(s string) string { return u.wrapANSI("33", s) }
func (u *cliUI) Red(s string) string    { return u.wrapANSI("31", s) }
func (u *cliUI) Cyan(s string) string   { return u.wrapANSI("36", s) }
func (u *cliUI) Dim(s string) string    { return u.wrapANSI("2", s) }
func (u *cliUI) Bold(s string) string   { return u.wrapANSI("1", s) }

func glyphPad(g string) string {
	if len(g) >= 2 && g == "OK" {
		return " "
	}
	return "  "
}

func (u *cliUI) Intro(title string) {
	if u == nil {
		return
	}
	fmt.Fprintf(u.out, "%s%s%s\n", u.Dim(u.glyphs.top), glyphPad(u.glyphs.top), u.Bold(title))
}

func (u *cliUI) Step(msg string) {
	if u == nil {
		return
	}
	fmt.Fprintf(u.out, "%s%s%s\n", u.Cyan(u.glyphs.step), glyphPad(u.glyphs.step), msg)
}

func (u *cliUI) StepDone(msg string) {
	if u == nil {
		return
	}
	fmt.Fprintf(u.out, "%s%s%s\n", u.Green(u.glyphs.done), glyphPad(u.glyphs.done), msg)
}

func (u *cliUI) StepWarn(msg string) {
	if u == nil {
		return
	}
	fmt.Fprintf(u.out, "%s%s%s\n", u.Yellow(u.glyphs.warn), glyphPad(u.glyphs.warn), msg)
}

func (u *cliUI) StepErr(msg string) {
	if u == nil {
		return
	}
	fmt.Fprintf(u.errOut, "%s%s%s\n", u.Red(u.glyphs.err), glyphPad(u.glyphs.err), msg)
}

func (u *cliUI) Info(msg string) {
	if u == nil {
		return
	}
	fmt.Fprintf(u.out, "%s%s%s\n", u.Dim(u.glyphs.info), glyphPad(u.glyphs.info), msg)
}

func (u *cliUI) Note(title, body string) {
	if u == nil {
		return
	}
	bar := u.Dim(u.glyphs.bar)
	if strings.TrimSpace(title) != "" {
		fmt.Fprintf(u.out, "%s  %s\n", bar, u.Bold(title))
	}
	trimmed := strings.TrimRight(body, "\n")
	if trimmed == "" {
		return
	}
	for _, line := range strings.Split(trimmed, "\n") {
		if line == "" {
			fmt.Fprintf(u.out, "%s\n", bar)
			continue
		}
		fmt.Fprintf(u.out, "%s    %s\n", bar, line)
	}
}

func (u *cliUI) Outro(msg string) {
	if u == nil {
		return
	}
	fmt.Fprintf(u.out, "%s%s%s\n", u.Dim(u.glyphs.end), glyphPad(u.glyphs.end), u.Bold(msg))
}
