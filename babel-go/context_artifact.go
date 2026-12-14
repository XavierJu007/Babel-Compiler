package main

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	contextArtifactTTL          = 15 * time.Minute
	maxContextArtifactTextBytes = 64 * 1024
)

type contextArtifactKey struct {
	textHash [32]byte
	encoding string
}

type contextArtifact struct {
	mu sync.Mutex

	origCount TokenCount

	nonProseChecked bool
	nonProse        bool

	litChecked   bool
	litComp      LiteralComposition
	preSkipMask  []bool
	preFMEnd     int
	preJSONSpans [][2]int

	localChecked  bool
	localCompiled string
	localOrigTok  int
	localCompTok  int
	localChanged  bool
}

var contextArtifactCache = newTTLLRU[contextArtifactKey, *contextArtifact](512)

func resetContextArtifactCache() {
	contextArtifactCache.Reset()
}

// getOrInitContextArtifact reuses original token counts and lazily memoizes
// structural prose/literal/local-compression artifacts across turns & sessions.
func getOrInitContextArtifact(ctx context.Context, text, encoding string) (*contextArtifact, TokenCount, bool) {
	if text == "" {
		return nil, TokenCount{}, true
	}
	if len(text) > maxContextArtifactTextBytes {
		origCount, err := measureTokensContext(ctx, text, encoding)
		if err != nil {
			return nil, TokenCount{Tokens: countProxyTokensContext(ctx, text, encoding)}, false
		}
		return nil, origCount, true
	}
	normEnc := normalizeTokenEncoding(encoding)
	key := contextArtifactKey{
		textHash: sha256StringSum(text),
		encoding: normEnc,
	}
	if art, ok := contextArtifactCache.Get(key); ok && art != nil {
		perfMetrics.contextArtifactHits.Add(1)
		return art, art.origCount, true
	}
	origCount, err := measureTokensContext(ctx, text, encoding)
	if err != nil {
		origCount = TokenCount{Tokens: countProxyTokensContext(ctx, text, encoding)}
		return nil, origCount, false
	}
	perfMetrics.contextArtifactMisses.Add(1)
	art := &contextArtifact{origCount: origCount}
	contextArtifactCache.Put(key, art, contextArtifactTTL)
	return art, origCount, true
}

func (a *contextArtifact) checkNonProse(text string) bool {
	if a == nil {
		return isNonProsePayload(text)
	}
	a.mu.Lock()
	if a.nonProseChecked {
		res := a.nonProse
		a.mu.Unlock()
		return res
	}
	a.mu.Unlock()

	res := isNonProsePayload(text)

	a.mu.Lock()
	if !a.nonProseChecked {
		a.nonProse = res
		a.nonProseChecked = true
	} else {
		res = a.nonProse
	}
	a.mu.Unlock()
	return res
}

func (a *contextArtifact) literalComposition(text, encoding string, origTok int) (LiteralComposition, []bool, int, [][2]int) {
	if a == nil {
		return measureLiteralCompositionWithPrecomputed(text, encoding, origTok, true)
	}
	a.mu.Lock()
	if a.litChecked {
		comp, mask, fmEnd, jsonSpans := a.litComp, a.preSkipMask, a.preFMEnd, a.preJSONSpans
		a.mu.Unlock()
		return comp, mask, fmEnd, jsonSpans
	}
	a.mu.Unlock()

	comp, mask, fmEnd, jsonSpans := measureLiteralCompositionWithPrecomputed(text, encoding, origTok, true)

	a.mu.Lock()
	if !a.litChecked {
		a.litComp = comp
		a.preSkipMask = mask
		a.preFMEnd = fmEnd
		a.preJSONSpans = jsonSpans
		a.litChecked = true
	} else {
		comp, mask, fmEnd, jsonSpans = a.litComp, a.preSkipMask, a.preFMEnd, a.preJSONSpans
	}
	a.mu.Unlock()
	return comp, mask, fmEnd, jsonSpans
}

func (a *contextArtifact) localCompressNoKeywords(text, encoding string, origTok int, hasPre bool, preSkipMask []bool, preFMEnd int, preJSONSpans [][2]int) (string, int, int, bool) {
	if a == nil {
		return localCompressDeterministicWithPrecomputed(text, encoding, nil, origTok, hasPre, preSkipMask, preFMEnd, preJSONSpans)
	}
	a.mu.Lock()
	if a.localChecked {
		c, o, ct, ch := a.localCompiled, a.localOrigTok, a.localCompTok, a.localChanged
		a.mu.Unlock()
		return c, o, ct, ch
	}
	a.mu.Unlock()

	c, o, ct, ch := localCompressDeterministicWithPrecomputed(text, encoding, nil, origTok, hasPre, preSkipMask, preFMEnd, preJSONSpans)

	a.mu.Lock()
	if !a.localChecked {
		a.localCompiled = c
		a.localOrigTok = o
		a.localCompTok = ct
		a.localChanged = ch
		a.localChecked = true
	} else {
		c, o, ct, ch = a.localCompiled, a.localOrigTok, a.localCompTok, a.localChanged
	}
	a.mu.Unlock()
	return c, o, ct, ch
}

type verifiedAdoptionKey struct {
	CacheKey              string
	ValidationMode        string
	PolicyVersion         string
	PromptHash            string
	AuditEndpoint         string
	AuditModel            string
	AuditCredSHA256       string
	ReaderEndpoint        string
	ReaderModel           string
	ReaderCredSHA256      string
	RequiredKeywords      string
	TokenEncoding         string
	AuditDisableThinking  bool
	AuditReasoningEffort  string
	ReaderDisableThinking bool
	ReaderReasoningEffort string
}

type verifiedAdoptionArtifact struct {
	compiled         string
	compTok          int
	validationMethod string
}

var verifiedAdoptionCache = newTTLLRU[verifiedAdoptionKey, *verifiedAdoptionArtifact](512)

func resetVerifiedAdoptionCache() {
	verifiedAdoptionCache.Reset()
}

func makeVerifiedAdoptionKey(cacheKey, mode, tokenEncoding string, auditor, reader Profile, keywords []string) verifiedAdoptionKey {
	normMode := normalizeValidationMode(mode)
	kwCopy := append([]string(nil), keywords...)
	sort.Strings(kwCopy)
	auditKey := resolveAPIKeyBestEffort(auditor.APIKey)
	auditCredSHA256 := sha256Hex(auditKey)
	readerCredSHA256 := auditCredSHA256
	if reader.APIKey != auditor.APIKey {
		readerKey := resolveAPIKeyBestEffort(reader.APIKey)
		if readerKey != auditKey {
			readerCredSHA256 = sha256Hex(readerKey)
		}
	}
	return verifiedAdoptionKey{
		CacheKey:              cacheKey,
		ValidationMode:        normMode,
		PolicyVersion:         expectedPolicyVersionForMode(normMode),
		PromptHash:            expectedPromptHashForMode(normMode),
		AuditEndpoint:         sanitizeEndpointForCacheKey(compilerRequestURL(auditor.BaseURL)),
		AuditModel:            auditor.Model,
		AuditCredSHA256:       auditCredSHA256,
		ReaderEndpoint:        sanitizeEndpointForCacheKey(compilerRequestURL(reader.BaseURL)),
		ReaderModel:           reader.Model,
		ReaderCredSHA256:      readerCredSHA256,
		RequiredKeywords:      strings.Join(kwCopy, "\x00"),
		TokenEncoding:         normalizeTokenEncoding(tokenEncoding),
		AuditDisableThinking:  auditor.DisableThinking,
		AuditReasoningEffort:  normalizeReasoningEffort(auditor.ReasoningEffort),
		ReaderDisableThinking: reader.DisableThinking,
		ReaderReasoningEffort: normalizeReasoningEffort(reader.ReasoningEffort),
	}
}
