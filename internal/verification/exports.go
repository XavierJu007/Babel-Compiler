package verification

import "regexp"

// Exported type aliases for deterministic guard outputs.
type (
	NumberOccurrence = numberOccurrence
	ConstraintClause = constraintClause
)

// CodeLiteral is a parsed inline/fenced code span.
type CodeLiteral struct {
	Start int
	End   int
	Body  string
}

// QuotedText is a parsed quoted string span.
type QuotedText struct {
	Start int
	End   int
	Raw   string
	Value string
}

const (
	MaxConstraintClauses    = maxConstraintClauses
	MaxShortModalSliceBytes = maxShortModalSliceBytes
	MaxShortModalClauses    = maxShortModalClauses
	MaxNumericWindowBytes   = maxNumericWindowBytes
)

// Exported regex patterns & lookup tables retained for prompt composition analyzers and parity tests.
var (
	TechnicalTokenRegex   = technicalTokenRegex
	TechnicalHeaderRegex  = technicalHeaderRegex
	TechnicalCLIFlagRegex = technicalCLIFlagRegex
	OutlineFenceRE        = outlineFenceRE
	TechURLBodyChar       = techURLBodyChar
	TechPathSegChar       = techPathSegChar
	TechSchemeContChar    = techSchemeContChar
)

// CheckLiteralInvariants verifies that protected quoted literals, code spans, and technical tokens survive.
func CheckLiteralInvariants(orig, comp string) []string {
	return checkLiteralInvariants(orig, comp)
}

// CheckDeterministicInvariants runs all local deterministic guards (literal, numeric, modal, keywords, symbols, legends).
func CheckDeterministicInvariants(orig, comp string, requiredKeywords []string) []string {
	return checkDeterministicInvariants(orig, comp, requiredKeywords)
}

// RunLocalGuards runs deterministic guards and categorizes issues into a structured GuardReport.
func RunLocalGuards(orig, comp string, requiredKeywords []string) GuardReport {
	var rep GuardReport
	rep.LiteralIssues = checkLiteralInvariants(orig, comp)
	all := checkDeterministicInvariants(orig, comp, requiredKeywords)
	if len(all) <= len(rep.LiteralIssues) {
		return rep
	}
	for _, issue := range all[len(rep.LiteralIssues):] {
		switch {
		case hasNumericIssuePrefix(issue):
			rep.NumericIssues = append(rep.NumericIssues, issue)
		case hasModalIssuePrefix(issue):
			rep.ModalIssues = append(rep.ModalIssues, issue)
		default:
			rep.OtherIssues = append(rep.OtherIssues, issue)
		}
	}
	return rep
}

func hasNumericIssuePrefix(issue string) bool {
	return ContainsSubstring(issue, "数值")
}

func hasModalIssuePrefix(issue string) bool {
	return ContainsSubstring(issue, "模态发生冲突")
}

func ContainsSubstring(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// CodeLiterals returns all inline/fenced code spans in s.
func CodeLiterals(s string) []CodeLiteral {
	raw := codeLiterals(s)
	if len(raw) == 0 {
		return nil
	}
	out := make([]CodeLiteral, len(raw))
	for i, c := range raw {
		out[i] = CodeLiteral{Start: c.start, End: c.end, Body: c.body}
	}
	return out
}

// QuotedTexts returns all quoted spans in s.
func QuotedTexts(s string) []QuotedText {
	raw := quotedTexts(s)
	if len(raw) == 0 {
		return nil
	}
	out := make([]QuotedText, len(raw))
	for i, q := range raw {
		out[i] = QuotedText{Start: q.start, End: q.end, Raw: q.raw, Value: q.value}
	}
	return out
}

func JSONContainerSpans(s string) [][2]int                      { return jsonContainerSpans(s) }
func ProtectedQuotedLiterals(s string) []string                 { return protectedQuotedLiterals(s) }
func TechnicalTokens(s string) map[string]bool                  { return technicalTokens(s) }
func ContainsLiteral(s, literal string) bool                    { return containsLiteral(s, literal) }
func ContainsTechnicalToken(s, token string) bool               { return containsTechnicalToken(s, token) }
func HasNewlyAddedLegendHeader(orig, comp string) string        { return hasNewlyAddedLegendHeader(orig, comp) }
func HasASCIIFoldAt(s string, pos int, lowerNeedle string) bool { return hasASCIIFoldAt(s, pos, lowerNeedle) }
func ToLowerASCIIFast(s string) string                          { return toLowerASCIIFast(s) }
func IsASCIIAlpha(b byte) bool                                  { return isASCIIAlpha(b) }
func IsASCIIDigit(b byte) bool                                  { return isASCIIDigit(b) }
func IsASCIIAlnum(b byte) bool                                  { return isASCIIAlnum(b) }
func IsASCIIIdentifier(b byte) bool                             { return isASCIIIdentifier(b) }
func IsASCIIWhitespace(b byte) bool                             { return isASCIIWhitespace(b) }
func IsRE2Space(b byte) bool                                    { return isRE2Space(b) }
func ScanTechRelPath(s string, i int) (int, int)                { return scanTechRelPath(s, i) }
func HasASCIIDigit(s string) bool                               { return hasASCIIDigit(s) }
func HasPotentialNumberedOutline(text string) bool              { return hasPotentialNumberedOutline(text) }

func NumberOccurrences(s string) []NumberOccurrence { return numberOccurrences(s) }
func NumberOccurrencesWithMask(s string, maskPtr *[]bool) []NumberOccurrence {
	return numberOccurrencesWithMask(s, maskPtr)
}
func AppendStandaloneNumberSpans(dst [][2]int, s string) [][2]int {
	return appendStandaloneNumberSpans(dst, s)
}
func ExtractStandaloneNumbers(s string) []string { return extractStandaloneNumbers(s) }
func AdjacentNumberSubject(prefix, op string) string {
	return adjacentNumberSubject(prefix, op)
}
func AdjacentNumberSubjectWithLoc(prefix, op string, opStart int) string {
	return adjacentNumberSubjectWithLoc(prefix, op, opStart)
}
func AdjacentNumberOperator(before, after string) string { return adjacentNumberOperator(before, after) }
func NormalizeNumberOperator(op string) string           { return normalizeNumberOperator(op) }
func ReverseNumberOperator(op string) string             { return reverseNumberOperator(op) }
func NumberNegationUncertain(prefix string) bool         { return numberNegationUncertain(prefix) }
func NormalizeNumberUnit(unit string) string             { return normalizeNumberUnit(unit) }

func ConstraintClauses(s string) []ConstraintClause          { return constraintClauses(s) }
func ConstraintClausesInvariant(s string) []ConstraintClause { return constraintClausesInvariant(s) }
func ConstraintKind(marker string) string                    { return constraintKind(marker) }
func NormalizeClause(s string) string                        { return normalizeClause(s) }
func LocalClausePrefix(s string) string                      { return localClausePrefix(s) }
func BoundedLocalModalScope(s string, pos int) (string, bool) {
	return boundedLocalModalScope(s, pos)
}
func MightHaveCoordinatedModal(rawBody string) bool    { return mightHaveCoordinatedModal(rawBody) }
func CoordinatedModalItems(rawBody string) []string    { return coordinatedModalItems(rawBody) }
func ExtractModalClauseBody(rawBody string) string     { return extractModalClauseBody(rawBody) }
func IsEmbeddedModifierMatch(s string, start, end int) bool {
	return isEmbeddedModifierMatch(s, start, end)
}
func AppendConstraintMarkerMatches(dst [][2]int, s string, limit int) [][2]int {
	return appendConstraintMarkerMatches(dst, s, limit)
}
func AppendShortModalClausesCore(s string, clauses []ConstraintClause, includeDisable bool) []ConstraintClause {
	return appendShortModalClausesCore(s, clauses, includeDisable)
}

func BabelStructureIssues(orig, cand string) []string   { return babelStructureIssues(orig, cand) }
func InheritedOutlineTitles(orig, cand string) []string { return inheritedOutlineTitles(orig, cand) }
func OutlineLiteralMask(text string) []bool             { return outlineLiteralMask(text) }
func OutlineLiteralMaskWithCode(text string, wantCodeMask bool) ([]bool, []bool) {
	return outlineLiteralMaskWithCode(text, wantCodeMask)
}
func OutlineLabelsProtected(text string) bool         { return outlineLabelsProtected(text) }
func OutlineSourceTitles(text string) map[string]bool { return outlineSourceTitles(text) }
func StructuralNumberSpans(text string) [][2]int      { return structuralNumberSpans(text) }
func TreeBranchCount(text string) int                 { return treeBranchCount(text) }
func BulletBranchCount(text string) int               { return bulletBranchCount(text) }

var _ *regexp.Regexp = TechnicalTokenRegex
