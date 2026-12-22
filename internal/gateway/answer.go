package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"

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
