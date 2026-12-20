package sshagent

import (
	"math/big"
	"testing"
	"time"
)

func TestHugeHostKeyInASessionBindIsCheapToRefuse(t *testing.T) {
	// ssh-rsa, e = 65537, n = a 60 KiB number: verifying a signature against it costs a lot of time, and the machine chooses the key.
	n := new(big.Int).Lsh(big.NewInt(1), 8*60*1024-1)
	n.Or(n, big.NewInt(1))
	w := (&wr{}).str([]byte("ssh-rsa")).str(big.NewInt(65537).Bytes())
	nb := append([]byte{0}, n.Bytes()...)
	w.str(nb)
	key := w.bytes()
	bind := BuildSessionBind(key, []byte("session id"), (&wr{}).str([]byte("ssh-rsa")).str(make([]byte, 7680)).bytes(), false)
	sb, err := ParseSessionBind(bind)
	if err != nil {
		return // refused while parsing: fine
	}
	start := time.Now()
	_, err = sb.Verify()
	if err == nil {
		t.Fatal("a bind with a nonsense signature verified")
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Errorf("checking one bind took %v: a machine could burn the daemon's processors with them", d)
	}
}
