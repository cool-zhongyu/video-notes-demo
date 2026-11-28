package main

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"
)

type httpError struct {
	Status  int
	Message string
}

func (e *httpError) Error() string { return e.Message }

func badRequest(message string) error {
	return &httpError{Status: http.StatusBadRequest, Message: message}
}

func notFound(message string) error {
	return &httpError{Status: http.StatusNotFound, Message: message}
}

func statusCode(err error) int {
	var failure *httpError
	if errors.As(err, &failure) {
		return failure.Status
	}
	return http.StatusInternalServerError
}

func errorMessage(err error) string {
	var failure *httpError
	if errors.As(err, &failure) {
		return failure.Message
	}
	return "服务处理失败，请稍后重试"
}

// textField mirrors the shared transcript schema: trimmed, 1..60000 characters.
func textField(value *string) (string, error) {
	if value == nil {
		return "", badRequest("请输入字幕")
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return "", badRequest("请输入字幕")
	}
	if utf8.RuneCountInString(trimmed) > maxTranscriptCharacters {
		return "", badRequest("字幕最多 60,000 字符")
	}
	return trimmed, nil
}

func requiredQuestion(value *string) (string, error) {
	if value == nil {
		return "", badRequest("请输入问题")
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return "", badRequest("请输入问题")
	}
	if utf8.RuneCountInString(trimmed) > 1000 {
		return "", badRequest("问题最多 1,000 字符")
	}
	return trimmed, nil
}

func validateCreate(input CreateTaskInput) (string, *string, *string, string, error) {
	source := input.Source
	if source != "sample" && source != "link" && source != "manual" {
		return "", nil, nil, "", badRequest("source 必须是 sample、link 或 manual 之一")
	}
	var urlValue *string
	if input.URL != nil {
		if utf8.RuneCountInString(*input.URL) > 4000 {
			return "", nil, nil, "", badRequest("链接最多 4,000 字符")
		}
		urlValue = input.URL
	}
	var title *string
	if input.Title != nil {
		trimmed := strings.TrimSpace(*input.Title)
		if utf8.RuneCountInString(trimmed) > 150 {
			return "", nil, nil, "", badRequest("标题最多 150 字符")
		}
		title = &trimmed
	}
	transcript := ""
	if input.Transcript != nil {
		value, err := textField(input.Transcript)
		if err != nil {
			return "", nil, nil, "", err
		}
		transcript = value
	}
	return source, urlValue, title, transcript, nil
}
