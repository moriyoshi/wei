package pluginstore

import (
	"encoding/json"

	"github.com/moriyoshi/wei/internal/logstore/remote"
)

func marshal(req remote.Request) ([]byte, error) { return json.Marshal(req) }

func unmarshal(b []byte) (remote.Response, error) {
	var r remote.Response
	err := json.Unmarshal(b, &r)
	return r, err
}
