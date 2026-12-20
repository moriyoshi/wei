package client_test

import (
	"net/http"
	"strconv"
	"strings"
)

func httpPost(url string) (int, error) {
	resp, err := http.Post(url, "text/plain", nil)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// scanCaps reads the words of an "agent caps [a b]" event.
func scanCaps(ev string, words *[]uint32) (bool, error) {
	rest, ok := strings.CutPrefix(ev, "agent caps [")
	if !ok {
		return false, nil
	}
	rest = strings.TrimSuffix(rest, "]")
	*words = nil
	for _, f := range strings.Fields(rest) {
		v, err := strconv.ParseUint(f, 10, 32)
		if err != nil {
			return false, err
		}
		*words = append(*words, uint32(v))
	}
	return true, nil
}
