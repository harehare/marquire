package handler

import (
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/harehare/marquire/internal/store"
)

const defaultPageSize = 50

type cursorJSON struct {
	T int64  `json:"t"`
	I string `json:"i"`
}

func pageFrom(size *int, token *string) (store.Page, error) {
	p := store.Page{Size: defaultPageSize}
	if size != nil {
		p.Size = *size
	}

	if token == nil || *token == "" {
		return p, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(*token)

	var c cursorJSON
	if err != nil || json.Unmarshal(raw, &c) != nil || c.I == "" {
		return p, errInvalid("page_token", "invalid page_token")
	}
	p.After = &store.Cursor{CreatedAt: time.UnixMicro(c.T).UTC(), ID: c.I}

	return p, nil
}

func nextToken(c *store.Cursor) *string {
	if c == nil {
		return nil
	}
	raw, _ := json.Marshal(cursorJSON{T: c.CreatedAt.UnixMicro(), I: c.ID})
	s := base64.RawURLEncoding.EncodeToString(raw)

	return &s
}
