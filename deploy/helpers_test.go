package deploy_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
)

type recorder struct {
	httptest.ResponseRecorder
	b bytes.Buffer
}

func (r *recorder) Write(p []byte) (int, error) { return r.b.Write(p) }
func (r *recorder) Header() http.Header {
	if r.HeaderMap == nil {
		r.HeaderMap = http.Header{}
	}

	return r.HeaderMap
}
func (r *recorder) WriteHeader(int) {}

func authed() *http.Request {
	req := httptest.NewRequest("GET", "/metrics", nil)
	req.Header.Set("Authorization", "Bearer t")

	return req
}
