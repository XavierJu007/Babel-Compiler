package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

func validateCandidateContext(ctx context.Context, req CompileReq, candidate string) (ValidationResult, int, error) {
	if strings.TrimSpace(req.Text) == "" || strings.TrimSpace(candidate) == "" || !utf8.ValidString(req.Text) || !utf8.ValidString(candidate) {
		return ValidationResult{}, http.StatusBadRequest, fmt.Errorf("原文和候选必须是非空 UTF-8 文本")
	}
	cfg := loadConfig()
	p, err := resolveCompileProfile(cfg, req)
	if err != nil {
		return ValidationResult{}, http.StatusBadRequest, err
	}
	if modelCallMetaFromContext(ctx).primaryProfile == nil {
		ctx = withPrimaryProfile(ctx, p)
	}
	auditor, err := resolveAuditProfile(cfg, p, "")
	if err != nil {
		return ValidationResult{}, http.StatusBadRequest, err
	}
	var result ValidationResult
	if p.ValidationMode == "blind" {
		reader, err := resolveReaderProfile(cfg, p)
		if err != nil {
			return ValidationResult{}, http.StatusBadRequest, err
		}
		result = runBlindValidationContext(ctx, reader, auditor, req.Text, candidate, req.RequiredKeywords)
	} else {
		result = runValidationContext(ctx, auditor, req.Text, candidate, req.RequiredKeywords)
	}
	status := http.StatusOK
	if result.Status == "error" {
		status = http.StatusBadGateway
	}
	return result, status, nil
}

// Validate an existing candidate without paying for generation or trusting its
// author's declaration of validity. A completed rejection is a normal result.
func candidateValidationHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	writeError := func(status int, err error) {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]string{"detail": err.Error()})
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(http.StatusMethodNotAllowed, fmt.Errorf("仅支持 POST"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2*1024*1024)
	defer r.Body.Close()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(http.StatusBadRequest, fmt.Errorf("无效验证请求: %w", err))
		return
	}
	if !utf8.Valid(raw) {
		writeError(http.StatusBadRequest, fmt.Errorf("验证请求必须为有效 UTF-8，未替换非法字节"))
		return
	}
	var req struct {
		CompileReq
		Candidate string `json:"candidate"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(http.StatusBadRequest, fmt.Errorf("无效验证请求: %w", err))
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		writeError(http.StatusBadRequest, fmt.Errorf("请求必须只有一个 JSON 对象"))
		return
	}
	valCtx := withModelCallOrigin(r.Context(), modelCallOriginManualWorkbench, "", "")
	result, status, err := validateCandidateContext(valCtx, req.CompileReq, req.Candidate)
	if err != nil {
		writeError(status, err)
		return
	}
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	json.NewEncoder(w).Encode(map[string]any{"validation": result})
}
