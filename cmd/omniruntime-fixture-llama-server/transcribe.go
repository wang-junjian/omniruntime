package main

import (
	"io"
	"net/http"
	"os"
	"sync/atomic"
	"time"
)

func serveFixtureTranscription(w http.ResponseWriter, r *http.Request, alias string, processing *atomic.Bool) {
	if err := r.ParseMultipartForm(25 * 1024 * 1024); err != nil {
		writeFixtureError(w, http.StatusBadRequest, "invalid_request", "fixture transcription multipart is invalid")
		return
	}
	defer r.MultipartForm.RemoveAll()
	if r.FormValue("model") != alias || r.FormValue("response_format") != "json" {
		writeFixtureError(w, http.StatusBadRequest, "invalid_request", "fixture transcription request is invalid")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil || header.Filename != "input.wav" {
		writeFixtureError(w, http.StatusBadRequest, "invalid_request", "fixture transcription file is missing")
		return
	}
	defer file.Close()
	if _, err := io.Copy(io.Discard, file); err != nil {
		writeFixtureError(w, http.StatusBadRequest, "invalid_request", "fixture transcription file is unreadable")
		return
	}
	processing.Store(true)
	defer processing.Store(false)
	if delay := fixtureDuration("OMNIRUNTIME_FIXTURE_LLAMA_TRANSCRIBE_DELAY_MS"); delay > 0 {
		if os.Getenv("OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT") == "1" {
			time.Sleep(delay)
		} else {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(delay):
			}
		}
	}
	language := r.FormValue("language")
	if language == "" {
		language = "auto"
	}
	writeFixtureJSON(w, map[string]string{"text": "FIXTURE 转写", "language": language})
}
