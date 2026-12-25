package main

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
)

const (
	maxTranslatedResponseBytes = 16 * 1024 * 1024
	maxTranslatedErrorBytes    = 64 * 1024
)

func normalizeRouteTargetProtocol(raw string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "", "openai", "anthropic", "gemini":
		return p, nil
	default:
		return "", fmt.Errorf("无效的目标协议 target_protocol %q（仅支持留空同协议直通或 openai / anthropic / gemini）", raw)
	}
}

func effectiveCandidateProtocol(incomingProto, targetProto string) string {
	tp := strings.ToLower(strings.TrimSpace(targetProto))
	if tp != "" {
		return tp
	}
	return strings.ToLower(strings.TrimSpace(incomingProto))
}

// isCrossProtocolCandidate reports whether forwarding to cand requires translating
// between incomingProto and cand.TargetProtocol. When TargetProtocol is empty or
// equals incomingProto, Babel keeps the zero-overhead same-protocol fast path.
func isCrossProtocolCandidate(incomingProto string, cand resolvedUpstreamCandidate) bool {
	tp := strings.ToLower(strings.TrimSpace(cand.TargetProtocol))
	if tp == "" {
		return false
	}
	return tp != strings.ToLower(strings.TrimSpace(incomingProto))
}

func formatTranslatedProtocolHeader(srcProto, dstProto string) string {
	s := strings.ToLower(strings.TrimSpace(srcProto))
	d := strings.ToLower(strings.TrimSpace(dstProto))
	if s == "" || d == "" || s == d {
		return ""
	}
	return sanitizeRouteHeaderValue(s + "->" + d)
}

func buildTranslatedCandidateURL(r *http.Request, targetProto, model string, isStream bool, cand resolvedUpstreamCandidate) (string, error) {
	base := strings.TrimSpace(cand.URL)
	if base == "" {
		return "", fmt.Errorf("上游地址为空")
	}
	switch strings.ToLower(strings.TrimSpace(targetProto)) {
	case "openai":
		return buildOpenAICompletionsURL(base), nil
	case "anthropic":
		return buildAnthropicMessagesURL(base), nil
	case "gemini":
		effModel := strings.TrimSpace(cand.ModelRewrite)
		if effModel == "" {
			effModel = strings.TrimSpace(model)
		}
		cleanModel, err := normalizeGeminiModelRewrite(effModel)
		if err != nil {
			return "", err
		}
		if cleanModel == "" {
			return "", fmt.Errorf("跨协议转发至 Gemini 上游时必须提供模型名或配置 model_rewrite")
		}
		action := ":generateContent"
		rawQuery := ""
		if isStream {
			action = ":streamGenerateContent"
			rawQuery = "alt=sse"
		}
		effPath := "/v1beta/models/" + cleanModel + action
		return buildGeminiProxyURL(base, effPath, rawQuery)
	default:
		return "", fmt.Errorf("不支持的跨协议目标: %s", targetProto)
	}
}

// translateRequestForCandidate converts a Babel-compressed incoming request body
// into cand's target protocol, returning the target URL, translated JSON body,
// target protocol name, and effective model name. Provider-exclusive features that
// cannot be represented faithfully return a typed *protocol.UnsupportedFeatureError.
func translateRequestForCandidate(
	r *http.Request,
	incomingProto string,
	cand resolvedUpstreamCandidate,
	compressedBody []byte,
	upstreamModel string,
	isStream bool,
) (targetURL string, translatedBody []byte, targetProto string, effectiveModel string, err error) {
	targetProto = effectiveCandidateProtocol(incomingProto, cand.TargetProtocol)
	reqPath := ""
	if r != nil && r.URL != nil {
		reqPath = r.URL.Path
	}
	encoded, canon, err := protocol.TranslateRequest(
		protocol.NormalizeKind(incomingProto),
		protocol.NormalizeKind(targetProto),
		compressedBody,
		protocol.TranslateRequestOptions{
			ModelOverride: strings.TrimSpace(cand.ModelRewrite),
			RequestPath:   reqPath,
			StreamHint:    isStream,
		},
	)
	if err != nil {
		return "", nil, targetProto, "", err
	}
	effectiveModel = firstNonEmpty(strings.TrimSpace(canon.Model), strings.TrimSpace(cand.ModelRewrite), strings.TrimSpace(upstreamModel))
	effStream := isStream || canon.Stream
	targetURL, err = buildTranslatedCandidateURL(r, targetProto, effectiveModel, effStream, cand)
	if err != nil {
		return "", nil, targetProto, effectiveModel, err
	}
	return targetURL, encoded, targetProto, effectiveModel, nil
}

func extractBearerOrRawAuth(val string) string {
	trimmed := strings.TrimSpace(val)
	if len(trimmed) >= 7 && strings.EqualFold(trimmed[:7], "Bearer ") {
		return strings.TrimSpace(trimmed[7:])
	}
	return trimmed
}

// extractCallerCredentialForTranslation reads the caller's own upstream API key
// from the incoming request headers/query so cross-protocol client-passthrough
// routes can place it into the target protocol's auth header. It NEVER borrows
// the Role-2 compiler key.
func extractCallerCredentialForTranslation(r *http.Request, incomingProto string) string {
	if r == nil {
		return ""
	}
	getHeader := func(name string) string {
		if !hasEffectiveRequestHeader(r.Header, name) {
			return ""
		}
		return strings.TrimSpace(r.Header.Get(name))
	}
	switch strings.ToLower(strings.TrimSpace(incomingProto)) {
	case "anthropic":
		if v := getHeader("x-api-key"); v != "" {
			return v
		}
		if v := getHeader("Authorization"); v != "" {
			return extractBearerOrRawAuth(v)
		}
	case "gemini":
		if v := getHeader("x-goog-api-key"); v != "" {
			return v
		}
		if r.URL != nil {
			if q := strings.TrimSpace(r.URL.Query().Get("key")); q != "" {
				return q
			}
		}
		if v := getHeader("Authorization"); v != "" {
			return extractBearerOrRawAuth(v)
		}
	default: // openai / responses
		if v := getHeader("Authorization"); v != "" {
			return extractBearerOrRawAuth(v)
		}
		if v := getHeader("api-key"); v != "" {
			return v
		}
		if v := getHeader("x-api-key"); v != "" {
			return v
		}
	}
	return ""
}

// prepareCrossProtocolRequestHeaders builds clean protocol-appropriate headers for
// a translated upstream request. Candidate APIKey wins when configured; otherwise
// the caller's own credential is remapped to the target protocol's auth header.
// Babel NEVER borrows the Role-2 compiler key.
func prepareCrossProtocolRequestHeaders(dst, src http.Header, incomingReq *http.Request, incomingProto, targetProto, candAPIKey string) error {
	copyProxyRequestHeaders(dst, src)
	// Strip all incoming auth & source-protocol-specific headers before applying target protocol headers.
	dst.Del("Authorization")
	dst.Del("Api-Key")
	dst.Del("X-Api-Key")
	dst.Del("X-Goog-Api-Key")
	dst.Del("Anthropic-Version")
	dst.Del("Anthropic-Beta")
	dst.Del("Anthropic-Dangerous-Direct-Browser-Access")
	dst.Del("X-Goog-Api-Client")
	dst.Del("X-Goog-User-Project")
	dst.Del("OpenAI-Organization")
	dst.Del("OpenAI-Project")
	dst.Del("OpenAI-Beta")

	dst.Set("Content-Type", "application/json")
	// Always request uncompressed identity responses so Babel can decode and translate cleanly.
	dst.Set("Accept-Encoding", "identity")

	tp := strings.ToLower(strings.TrimSpace(targetProto))
	if tp == "anthropic" {
		dst.Set("anthropic-version", "2023-06-01")
	}

	if strings.TrimSpace(candAPIKey) != "" {
		return applyCandidateAuthHeaders(dst, tp, candAPIKey)
	}
	callerCred := extractCallerCredentialForTranslation(incomingReq, incomingProto)
	if callerCred == "" {
		return nil
	}
	switch tp {
	case "anthropic":
		dst.Set("x-api-key", callerCred)
	case "gemini":
		dst.Set("x-goog-api-key", callerCred)
	default:
		dst.Set("Authorization", "Bearer "+callerCred)
	}
	return nil
}

func proxyUpstreamUsageFromCanonical(u protocol.CanonicalUsage) proxyUpstreamUsage {
	return proxyUpstreamUsage{
		PromptTokens:        u.PromptTokens,
		CachedTokens:        u.CachedTokens,
		CacheCreationTokens: u.CacheCreationTokens,
	}
}

func isZlibHeader(cmf, flg byte) bool {
	return cmf&0x0f == 8 && (cmf>>4) <= 7 && (flg&0x20) == 0 && (int(cmf)*256+int(flg))%31 == 0
}

func decompressReaderForTranslation(r io.Reader, contentEncoding string) (io.Reader, func(), error) {
	switch strings.ToLower(strings.TrimSpace(contentEncoding)) {
	case "", "identity":
		return r, func() {}, nil
	case "gzip", "x-gzip":
		gr, err := gzip.NewReader(r)
		if err != nil {
			return nil, func() {}, err
		}
		return gr, func() { _ = gr.Close() }, nil
	case "deflate":
		br := bufio.NewReader(r)
		hdr, peekErr := br.Peek(2)
		if peekErr != nil && !errors.Is(peekErr, io.EOF) {
			return nil, func() {}, peekErr
		}
		if len(hdr) == 2 && isZlibHeader(hdr[0], hdr[1]) {
			zr, zErr := zlib.NewReader(br)
			if zErr != nil {
				return nil, func() {}, zErr
			}
			return zr, func() { _ = zr.Close() }, nil
		}
		fr := flate.NewReader(br)
		return fr, func() { _ = fr.Close() }, nil
	default:
		return nil, func() {}, fmt.Errorf("不支持的上游 Content-Encoding: %s", contentEncoding)
	}
}

func readBoundedForTranslation(resp *http.Response, body io.Reader, limit int64) ([]byte, error) {
	ce := normalizeProxyContentEncoding(resp.Header)
	reader, closer, err := decompressReaderForTranslation(body, ce)
	if err != nil {
		return nil, err
	}
	defer closer()
	raw, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("上游响应正文超过 %d 字节转换上限", limit)
	}
	return raw, nil
}

func mapHTTPStatusToProxyErrorType(status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "authentication_error"
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "invalid_request_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	default:
		return "api_error"
	}
}

// handleTranslatedProxyResponse translates an upstream response (error, non-streaming
// JSON, or real-time SSE stream) from targetProto back to incomingProto while preserving
// Babel's exact upstream usage telemetry and mid-stream truncation guards.
func handleTranslatedProxyResponse(
	w http.ResponseWriter,
	r *http.Request,
	adapter proxyProtocolAdapter,
	incomingProto string,
	targetProto string,
	responseModel string,
	resp *http.Response,
	respBody io.Reader,
	isStream bool,
	upstreamOK bool,
	reqStartedAt time.Time,
	logIDs []string,
	estOrigTotal int,
	estCompTotal int,
	bookSuccess func(proxyUpstreamUsage),
	failMidStream func(decision, note string, isUpstreamErr bool),
) {
	w.Header().Del("Content-Encoding")
	w.Header().Del("Content-Length")

	if !upstreamOK {
		rawErr, _ := readBoundedForTranslation(resp, respBody, maxTranslatedErrorBytes)
		msg := protocol.ExtractErrorMessage(protocol.NormalizeKind(targetProto), rawErr)
		if msg == "" {
			msg = fmt.Sprintf("上游返回 HTTP %d", resp.StatusCode)
		}
		writeProxyError(w, adapter.protocol, resp.StatusCode, mapHTTPStatusToProxyErrorType(resp.StatusCode), msg)
		bookSuccess(proxyUpstreamUsage{})
		return
	}

	useSSE := isEventStreamResponse(resp) || isStream
	if !useSSE {
		rawUp, err := readBoundedForTranslation(resp, respBody, maxTranslatedResponseBytes)
		if err != nil {
			if r.Context().Err() == nil {
				failMidStream("upstream_error", "读取跨协议上游响应失败："+sanitizeOutboundError(err).Error(), true)
				writeProxyError(w, adapter.protocol, http.StatusBadGateway, "api_error", fmt.Sprintf("上游响应读取失败: %s", sanitizeOutboundError(err).Error()))
				return
			}
			failMidStream("canceled", "客户端提前断开，响应未完成", false)
			return
		}
		outBytes, canonResp, err := protocol.TranslateResponse(
			protocol.NormalizeKind(targetProto),
			protocol.NormalizeKind(incomingProto),
			rawUp,
			responseModel,
		)
		if err != nil {
			failMidStream("upstream_error", "跨协议响应转换失败："+err.Error(), true)
			writeProxyError(w, adapter.protocol, http.StatusBadGateway, "api_error", fmt.Sprintf("跨协议响应转换失败: %v", err))
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(resp.StatusCode)
		if copyErr := copyProxyBodyWithWriteDeadline(w, bytes.NewReader(outBytes), nil, proxyStreamWriteTimeout()); copyErr != nil {
			if r.Context().Err() == nil {
				failMidStream("upstream_error", "写回跨协议响应失败："+sanitizeOutboundError(copyErr).Error(), true)
				panic(http.ErrAbortHandler)
			}
			failMidStream("canceled", "客户端提前断开，响应未完成", false)
			return
		}
		realUsage := proxyUpstreamUsageFromCanonical(canonResp.Usage)
		if realUsage.PromptTokens > 0 {
			applyUpstreamUsageDetails(logIDs, estOrigTotal, estCompTotal, realUsage)
		}
		bookSuccess(realUsage)
		return
	}

	translator, err := protocol.NewStreamTranslator(targetProto, incomingProto, responseModel)
	if err != nil {
		failMidStream("upstream_error", "初始化流式协议转换器失败："+err.Error(), true)
		writeProxyError(w, adapter.protocol, http.StatusBadGateway, "api_error", err.Error())
		return
	}
	streamReader, closer, decErr := decompressReaderForTranslation(respBody, normalizeProxyContentEncoding(resp.Header))
	if decErr != nil {
		failMidStream("upstream_error", "解压跨协议流式响应失败："+decErr.Error(), true)
		writeProxyError(w, adapter.protocol, http.StatusBadGateway, "api_error", decErr.Error())
		return
	}
	defer closer()

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(resp.StatusCode)

	pw := newProxyDeadlineWriter(w, proxyStreamWriteTimeout())
	defer pw.Clear()
	if err := pw.WriteAndFlush(nil); err != nil {
		failMidStream("canceled", "客户端提前断开，流式响应未完成", false)
		return
	}

	bufPtr := proxyStreamBufPool.Get().(*[]byte)
	defer putProxyStreamBuf(bufPtr)
	buf := *bufPtr
	firstChunkRecorded := false
	firstContentRecorded := false

	for {
		n, readErr := streamReader.Read(buf)
		if n > 0 {
			chunkStart := time.Now()
			if !firstChunkRecorded {
				firstChunkRecorded = true
				perfMetrics.firstChunkLatency.Record(chunkStart.Sub(reqStartedAt).Milliseconds())
			}
			emitted, feedErr := translator.Feed(buf[:n])
			if len(emitted) > 0 {
				if writeErr := pw.WriteAndFlush(emitted); writeErr != nil {
					failMidStream("canceled", "客户端提前断开，流式响应未完成", false)
					return
				}
				if !firstContentRecorded && translator.SawContentData() {
					firstContentRecorded = true
					perfMetrics.ttftLatency.Record(chunkStart.Sub(reqStartedAt).Milliseconds())
				}
			}
			perfMetrics.sseForwardDelayUS.Record(time.Since(chunkStart).Microseconds())
			if feedErr != nil {
				failMidStream("upstream_error", "跨协议 SSE 流转换错误："+feedErr.Error(), true)
				panic(http.ErrAbortHandler)
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				if r.Context().Err() == nil {
					failMidStream("upstream_error", "上游 SSE 流中途中断："+sanitizeOutboundError(readErr).Error(), true)
					panic(http.ErrAbortHandler)
				}
				failMidStream("canceled", "客户端提前断开，流式响应未完成", false)
				return
			}
			break
		}
	}

	tail, flushErr := translator.Flush()
	if len(tail) > 0 {
		if writeErr := pw.WriteAndFlush(tail); writeErr != nil {
			failMidStream("canceled", "客户端提前断开，流式响应未完成", false)
			return
		}
	}
	if flushErr != nil {
		failMidStream("upstream_error", "跨协议 SSE 流转换错误："+flushErr.Error(), true)
		panic(http.ErrAbortHandler)
	}

	if translator.HasError() {
		failMidStream("upstream_error", "上游 SSE 流内返回错误帧，未计入有效节省", true)
		return
	}
	if !translator.IsComplete() {
		if r.Context().Err() != nil {
			failMidStream("canceled", "客户端提前断开，流式响应未完成", false)
			return
		}
		failMidStream("upstream_error", "上游 SSE 流未收到协议结束标记即提前结束，未计入有效节省", true)
		panic(http.ErrAbortHandler)
	}

	realUsage := proxyUpstreamUsageFromCanonical(translator.Usage())
	if realUsage.PromptTokens > 0 {
		applyUpstreamUsageDetails(logIDs, estOrigTotal, estCompTotal, realUsage)
	}
	bookSuccess(realUsage)
}
