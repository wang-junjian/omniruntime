package llama

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
)

type TranscriptionRequest struct {
	Model    string
	Language string
	File     io.Reader
}

type TranscriptionResponse struct {
	Text     string `json:"text"`
	Language string `json:"language,omitempty"`
}

func (c *Client) Transcribe(ctx context.Context, transcription TranscriptionRequest) (TranscriptionResponse, error) {
	if transcription.Model != c.config.InstanceID || transcription.File == nil {
		return TranscriptionResponse{}, errors.New("invalid upstream llama transcription request")
	}
	reader, writer := io.Pipe()
	multipartWriter := multipart.NewWriter(writer)
	go func() {
		var err error
		defer func() {
			if err != nil {
				_ = writer.CloseWithError(err)
				return
			}
			_ = writer.Close()
		}()
		if err = multipartWriter.WriteField("model", transcription.Model); err != nil {
			return
		}
		if err = multipartWriter.WriteField("response_format", "json"); err != nil {
			return
		}
		if transcription.Language != "" && transcription.Language != "auto" {
			if err = multipartWriter.WriteField("language", transcription.Language); err != nil {
				return
			}
		}
		var part io.Writer
		part, err = multipartWriter.CreateFormFile("file", "input.wav")
		if err != nil {
			return
		}
		if _, err = io.Copy(part, transcription.File); err != nil {
			return
		}
		err = multipartWriter.Close()
	}()

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/v1/audio/transcriptions", reader)
	if err != nil {
		_ = reader.CloseWithError(err)
		return TranscriptionResponse{}, err
	}
	request.Header.Set("Content-Type", multipartWriter.FormDataContentType())
	response, err := c.http.Do(request)
	if err != nil {
		_ = reader.Close()
		return TranscriptionResponse{}, err
	}
	defer response.Body.Close()
	if err := requireSuccess(response); err != nil {
		return TranscriptionResponse{}, err
	}
	var result TranscriptionResponse
	if err := decodeBoundedJSON(response.Body, &result); err != nil {
		return TranscriptionResponse{}, fmt.Errorf("decode llama transcription: %w", err)
	}
	return result, nil
}
