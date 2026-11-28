package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const maxRequestBytes = 400 * 1024

type App struct {
	service *TaskService
	handler http.Handler
}

func NewApp(media AcquireFunc) (*App, error) {
	service, err := NewTaskService(os.Getenv("DATA_DIR"), media)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, service.Config())
	})
	mux.HandleFunc("GET /tasks", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, service.List())
	})
	mux.HandleFunc("POST /tasks", func(w http.ResponseWriter, r *http.Request) {
		var body CreateTaskInput
		if err := decodeBody(w, r, &body); err != nil {
			writeError(w, err)
			return
		}
		task, err := service.Create(body)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, task)
	})
	mux.HandleFunc("GET /tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		task, err := service.Get(r.PathValue("id"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, task)
	})
	mux.HandleFunc("GET /tasks/{id}/transcript", func(w http.ResponseWriter, r *http.Request) {
		segments, err := service.Transcript(r.PathValue("id"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, segments)
	})
	mux.HandleFunc("POST /tasks/{id}/transcript", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Transcript *string `json:"transcript"`
		}
		if err := decodeBody(w, r, &body); err != nil {
			writeError(w, err)
			return
		}
		task, err := service.AttachTranscript(r.PathValue("id"), body.Transcript)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, task)
	})
	mux.HandleFunc("POST /tasks/{id}/retry", func(w http.ResponseWriter, r *http.Request) {
		// The retry endpoint ignores the request body, matching the previous API.
		task, err := service.Retry(r.PathValue("id"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, task)
	})
	mux.HandleFunc("POST /tasks/{id}/resummarize", func(w http.ResponseWriter, r *http.Request) {
		task, err := service.Resummarize(r.PathValue("id"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, task)
	})
	mux.HandleFunc("POST /tasks/{id}/reindex", func(w http.ResponseWriter, r *http.Request) {
		task, err := service.Reindex(r.PathValue("id"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, task)
	})
	mux.HandleFunc("POST /tasks/{id}/search", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query *string `json:"query"`
			TopK  *int    `json:"topK"`
		}
		if err := decodeBody(w, r, &body); err != nil {
			writeError(w, err)
			return
		}
		if body.Query == nil {
			writeError(w, badRequest("请输入检索问题"))
			return
		}
		topK := 5
		if body.TopK != nil {
			topK = *body.TopK
		}
		hits, err := service.Search(r.PathValue("id"), *body.Query, topK)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, hits)
	})
	mux.HandleFunc("GET /tasks/{id}/chunks", func(w http.ResponseWriter, r *http.Request) {
		chunks, err := service.Chunks(r.PathValue("id"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, chunks)
	})
	mux.HandleFunc("GET /tasks/{id}/messages", func(w http.ResponseWriter, r *http.Request) {
		messages, err := service.Messages(r.PathValue("id"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, messages)
	})
	mux.HandleFunc("GET /tasks/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		notes, cancel, err := service.SubscribeNotes(r.PathValue("id"))
		if err != nil {
			writeError(w, err)
			return
		}
		defer cancel()
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeError(w, errors.New("当前服务不支持流式响应"))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		fmt.Fprint(w, "retry: 3000\n\n")
		flusher.Flush()
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case text, open := <-notes:
				if !open {
					return
				}
				payload, _ := json.Marshal(map[string]string{"text": text})
				if _, err := fmt.Fprintf(w, "event: note\ndata: %s\n\n", payload); err != nil {
					return
				}
				flusher.Flush()
			case <-ticker.C:
				if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
					return
				}
				flusher.Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("POST /tasks/{id}/questions/stream", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Question *string `json:"question"`
		}
		if err := decodeBody(w, r, &body); err != nil {
			writeError(w, err)
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeError(w, errors.New("当前服务不支持流式响应"))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		send := func(event string, data any) error {
			payload, err := json.Marshal(data)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, payload); err != nil {
				return err
			}
			flusher.Flush()
			return nil
		}
		if err := service.QuestionStream(r.PathValue("id"), body.Question, send); err != nil {
			_ = send("error", map[string]string{"message": err.Error()})
		}
	})
	mux.HandleFunc("POST /tasks/{id}/questions", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Question *string `json:"question"`
		}
		if err := decodeBody(w, r, &body); err != nil {
			writeError(w, err)
			return
		}
		answer, err := service.Question(r.PathValue("id"), body.Question)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, answer)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, errorBody{
			StatusCode: http.StatusNotFound,
			Message:    "没有找到这个接口",
			Error:      http.StatusText(http.StatusNotFound),
		})
	})
	return &App{service: service, handler: withCORS(mux)}, nil
}

func (a *App) Handler() http.Handler { return a.handler }

func (a *App) Close() { a.service.Close() }

type errorBody struct {
	StatusCode int    `json:"statusCode"`
	Message    string `json:"message"`
	Error      string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
}

func writeError(w http.ResponseWriter, err error) {
	status := statusCode(err)
	writeJSON(w, status, errorBody{StatusCode: status, Message: errorMessage(err), Error: http.StatusText(status)})
}

func decodeBody(w http.ResponseWriter, r *http.Request, target any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return &httpError{Status: http.StatusRequestEntityTooLarge, Message: "请求体过大"}
		}
		if errors.Is(err, io.EOF) {
			return badRequest("请求体不能为空")
		}
		return badRequest("请求格式不正确")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return badRequest("请求格式不正确")
	}
	return nil
}

func allowedOrigins() map[string]struct{} {
	configured := os.Getenv("CORS_ORIGINS")
	if strings.TrimSpace(configured) == "" {
		configured = "http://localhost:8082,http://127.0.0.1:8082,http://localhost:8081,http://127.0.0.1:8081"
	}
	origins := make(map[string]struct{})
	for _, origin := range strings.Split(configured, ",") {
		if trimmed := strings.TrimSpace(origin); trimmed != "" {
			origins[trimmed] = struct{}{}
		}
	}
	return origins
}

func withCORS(next http.Handler) http.Handler {
	origins := allowedOrigins()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" {
			if _, ok := origins[origin]; ok {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Methods", "GET,HEAD,PUT,PATCH,POST,DELETE")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			}
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
