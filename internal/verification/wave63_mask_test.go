package verification

import (
	"slices"
	"testing"
)

func TestWave63OutlineLiteralMaskWithCodeIntoParity(t *testing.T) {
	cases := []string{
		"",
		"plain text without quotes or code",
		"inline `code` and \"quoted\" and 'single' and don't",
		"```go\nfunc f() { return \"x\" }\n```\noutside \"literal\" and 「中文引用」",
		"unmatched ``` fence\n1. still literal\n2. still literal",
		"~~~bash\necho 1\n~~~\nnext line “smart” ‘quote’ 『book』",
	}
	// Pre-fill reusable buffers with all true to verify clean zeroing on every call.
	dirtyMask := make([]bool, 1024)
	dirtyCode := make([]bool, 1024)
	for i := range dirtyMask {
		dirtyMask[i] = true
		dirtyCode[i] = true
	}

	for i, tc := range cases {
		for _, wantCode := range []bool{false, true} {
			wantMask, wantCodeMask := OutlineLiteralMaskWithCode(tc, wantCode)
			for k := range dirtyMask {
				dirtyMask[k] = true
				dirtyCode[k] = true
			}
			gotMask, gotCode := OutlineLiteralMaskWithCodeInto(tc, wantCode, dirtyMask[:0], dirtyCode[:0])
			if !slices.Equal(gotMask, wantMask) {
				t.Fatalf("case %d (wantCode=%v) mask mismatch:\ngot:  %v\nwant: %v", i, wantCode, gotMask, wantMask)
			}
			if (gotCode == nil) != (wantCodeMask == nil) || !slices.Equal(gotCode, wantCodeMask) {
				t.Fatalf("case %d (wantCode=%v) codeMask mismatch:\ngot:  %v\nwant: %v", i, wantCode, gotCode, wantCodeMask)
			}
		}
	}
}
