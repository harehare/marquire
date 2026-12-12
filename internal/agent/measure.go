package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/harehare/marquire/internal/datakey"
)

// measureEvery is how often a running instance's size is read. It is the only thing the agent
// asks mq-db for besides starting it; the monitor key cannot read data.
const measureEvery = time.Minute

// measure reads the store size and document count from mq-db's /version with its monitor key.
func (p *proc) measure() (bytes, docs int64, err error) {
	if len(p.keys) == 0 {
		return 0, 0, fmt.Errorf("no key")
	}

	req, err := http.NewRequest("GET", "http://"+p.addr+"/version", nil)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+datakey.Derive(p.keys[0], datakey.Monitor))

	res, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return 0, 0, fmt.Errorf("/version answered %d", res.StatusCode)
	}

	var v struct {
		StoreBytes *int64 `json:"store_bytes"`
		Documents  *int64 `json:"documents"`
	}
	if err := json.NewDecoder(res.Body).Decode(&v); err != nil {
		return 0, 0, err
	}

	if v.StoreBytes == nil || v.Documents == nil {
		return 0, 0, fmt.Errorf("/version has no size") // an mq-db that does not report it
	}

	return *v.StoreBytes, *v.Documents, nil
}
