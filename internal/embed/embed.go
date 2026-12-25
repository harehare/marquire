// Package embed turns text into vectors through an OpenAI-compatible /embeddings API.
package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const maxAnswer = 64 << 20

// ErrRefused is an answer that sending the same text again would not change.
var ErrRefused = errors.New("embeddings: the text was refused")

type Client struct {
	url, model, key string
	dimensions      int
	http            *http.Client
}

// New takes the API's base URL, such as http://localhost:11434/v1. dimensions 0 leaves the size to the model.
func New(base, model, key string, dimensions int) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("the embeddings URL must be an http or https address, such as http://localhost:11434/v1")
	}

	if model == "" {
		return nil, errors.New("an embeddings URL needs a model")
	}

	if dimensions < 0 {
		return nil, errors.New("embedding dimensions cannot be negative")
	}

	return &Client{url: strings.TrimRight(base, "/") + "/embeddings", model: model, key: key, dimensions: dimensions,
		// A redirect could carry the key and the documents to another host.
		http: &http.Client{Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// ID names what made a vector. Vectors with different IDs cannot be compared.
func (c *Client) ID() string {
	if c.dimensions == 0 {
		return c.model
	}

	return c.model + "/" + strconv.Itoa(c.dimensions)
}

// Embed returns a vector for each text, in order.
func (c *Client) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	in := map[string]any{"model": c.model, "input": texts}
	if c.dimensions > 0 {
		in["dimensions"] = c.dimensions
	}

	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}

	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embeddings: %w", err)
	}
	defer res.Body.Close()

	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return nil, fmt.Errorf("%w (%d)", ErrRefused, res.StatusCode)
	default:
		return nil, fmt.Errorf("embeddings: the API answered %d", res.StatusCode)
	}

	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxAnswer)).Decode(&out); err != nil {
		return nil, fmt.Errorf("embeddings: unreadable answer: %w", err)
	}

	vs := make([][]float32, len(texts))
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(vs) || len(d.Embedding) == 0 {
			return nil, errors.New("embeddings: the answer does not match the request")
		}
		vs[d.Index] = d.Embedding
	}

	for _, v := range vs {
		if v == nil {
			return nil, errors.New("embeddings: the answer lacks a vector")
		}
	}

	return vs, nil
}
