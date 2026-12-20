package spice

import "io"

// ReadMessage reads one header and body from a stream. The body is a new
// slice of at most MaxMessageSize bytes.
func ReadMessage(r io.Reader, mini bool) (Header, []byte, error) {
	var hb [FullHeaderLen]byte
	n := HeaderLen(mini)
	if _, err := io.ReadFull(r, hb[:n]); err != nil {
		return Header{}, nil, err
	}
	h, err := DecodeHeader(hb[:n], mini)
	if err != nil {
		return h, nil, err
	}
	body, err := ReadBody(r, int(h.Size))
	return h, body, err
}

// WriteMessage writes header and body with a single Write call.
func WriteMessage(w io.Writer, typ uint16, body []byte, serial uint64, mini bool) error {
	_, err := w.Write(Marshal(typ, body, serial, mini))
	return err
}

// ReadBody reads n bytes. A large body is read in chunks, so that memory
// is committed only as data really arrives and a lying size field cannot
// force a big allocation on its own.
func ReadBody(r io.Reader, n int) ([]byte, error) {
	const chunk = 1 << 20
	if n <= chunk {
		b := make([]byte, n)
		_, err := io.ReadFull(r, b)
		return b, err
	}
	b := make([]byte, 0, chunk)
	for len(b) < n {
		step := min(n-len(b), chunk)
		if cap(b)-len(b) < step {
			nb := make([]byte, len(b), min(n, max(2*cap(b), len(b)+step)))
			copy(nb, b)
			b = nb
		}
		m, err := io.ReadFull(r, b[len(b):len(b)+step])
		b = b[:len(b)+m]
		if err != nil {
			return b, err
		}
	}
	return b, nil
}
