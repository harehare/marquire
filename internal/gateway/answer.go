package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/problem"
)

// maxAnswer is the largest answer of one query that is relayed.
const maxAnswer = 32 << 20

// refuseLargeAnswer replaces an answer over maxAnswer with a problem that says so. One that does
// not declare its length is cut off instead, which the caller sees as a broken response.
func refuseLargeAnswer(resp *http.Response) error {
	if resp.ContentLength < 0 {
		resp.Body = &cappedBody{ReadCloser: resp.Body, left: maxAnswer}
		return nil
	}

	if resp.ContentLength <= maxAnswer {
		return nil
	}
	resp.Body.Close()

	body, _ := json.Marshal(map[string]any{"type": "urn:marquire:problem:" + string(problem.PayloadTooLarge), "title": "Payload Too Large",
		"status": http.StatusRequestEntityTooLarge, "detail": "the answer is over " + strconv.Itoa(maxAnswer>>20) + " MiB; ask for less, with LIMIT or fewer columns"})
	resp.StatusCode, resp.Status = http.StatusRequestEntityTooLarge, ""
	resp.Header = http.Header{"Content-Type": {"application/problem+json"}, "Content-Length": {strconv.Itoa(len(body))}}
	resp.ContentLength, resp.Body = int64(len(body)), io.NopCloser(bytes.NewReader(body))

	return nil
}

// serverTiming says how long the database took to answer, apart from the time on the way to and
// from the caller.
func serverTiming(took time.Duration) string {
	return "db;dur=" + strconv.FormatFloat(float64(took.Microseconds())/1000, 'f', 1, 64)
}

// maxRefusal is the longest answer of a database to a refused request that is put in a problem.
const maxRefusal = 64 << 10

// describeRefusal turns what a database says to a request it refuses, {"error": "..."} or plain
// text, into the problem every other error of the API is. "error" keeps the message where
// clients have been reading it.
func describeRefusal(resp *http.Response) error {
	if resp.StatusCode < 400 || resp.StatusCode >= 500 || resp.ContentLength < 0 || resp.ContentLength > maxRefusal {
		return nil
	}

	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return err
	}

	body := refusalProblem(resp.StatusCode, raw)
	resp.Header.Set("Content-Type", "application/problem+json")
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	resp.ContentLength, resp.Body = int64(len(body)), io.NopCloser(bytes.NewReader(body))

	return nil
}

func refusalProblem(status int, raw []byte) []byte {
	var said struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &said) != nil || said.Error == "" {
		said.Error = strings.TrimSpace(string(raw))
	}

	code := problem.BadRequest
	switch status {
	case http.StatusNotFound:
		code = problem.NotFound
	case http.StatusConflict:
		code = problem.Conflict
	case http.StatusRequestEntityTooLarge:
		code = problem.PayloadTooLarge
	case http.StatusUnprocessableEntity:
		code = problem.InvalidRequest
	}

	body, _ := json.Marshal(map[string]any{"type": "urn:marquire:problem:" + string(code), "title": http.StatusText(status),
		"status": status, "detail": said.Error, "error": said.Error})

	return body
}

type cappedBody struct {
	io.ReadCloser
	left int
}

func (c *cappedBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	if c.left -= n; c.left < 0 {
		return 0, io.ErrUnexpectedEOF
	}

	return n, err
}
