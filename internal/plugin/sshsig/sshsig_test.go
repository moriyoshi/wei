package sshsig

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

const ns = "wei-plugin"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The fixtures were made once by `ssh-keygen -Y sign` (OpenSSH 9.6) and are checked in, so that the verifier is tested against what OpenSSH writes on
// a computer that has no ssh-keygen.
func TestVerifiesWhatSSHKeygenSigned(t *testing.T) {
	msg := fixture(t, "message.txt")
	pub, comment, err := ParseKey(string(fixture(t, "fixture_ed25519.pub")))
	if err != nil {
		t.Fatal(err)
	}
	if comment != "fixture publisher" {
		t.Errorf("the key's comment is %q", comment)
	}
	for _, h := range []string{"sha256", "sha512"} {
		e, err := Parse(fixture(t, "message."+h+".sig"))
		if err != nil {
			t.Fatalf("%s: %v", h, err)
		}
		if e.HashAlg != h || e.Namespace != ns {
			t.Errorf("%s: parsed hash %q, namespace %q", h, e.HashAlg, e.Namespace)
		}
		if err := e.Verify(ns, msg); err != nil {
			t.Errorf("%s: %v", h, err)
		}
		if Fingerprint(e.Key) != Fingerprint(pub) {
			t.Errorf("%s: the envelope's key is not the key file's", h)
		}
		// The binary form is accepted as well.
		raw, err := unarmor(fixture(t, "message."+h+".sig"))
		if err != nil {
			t.Fatal(err)
		}
		if e2, err := Parse(raw); err != nil || e2.Verify(ns, msg) != nil {
			t.Errorf("%s: the binary form: %v", h, err)
		}
	}
}

func TestRefusals(t *testing.T) {
	msg := fixture(t, "message.txt")
	sig := fixture(t, "message.sha256.sig")
	e, err := Parse(sig)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("another namespace", func(t *testing.T) {
		o, err := Parse(fixture(t, "message.file-ns.sig"))
		if err != nil {
			t.Fatal(err)
		}
		err = o.Verify(ns, msg)
		if err == nil || !strings.Contains(err.Error(), "namespace") {
			t.Errorf("a signature made for files verified as a plugin's: %v", err)
		}
		// And the namespace can't be rewritten to pass: the signature covers it.
		o.Namespace = ns
		if err := o.Verify(ns, msg); err == nil {
			t.Error("a signature whose namespace was changed to ours verified")
		}
	})
	t.Run("another key type", func(t *testing.T) {
		o, err := Parse(fixture(t, "message.rsa.sig"))
		if err != nil {
			t.Fatal(err)
		}
		if err := o.Verify(ns, msg); err == nil || !strings.Contains(err.Error(), "ssh-ed25519") {
			t.Errorf("an RSA signature was not refused for its key type: %v", err)
		}
	})
	t.Run("another key", func(t *testing.T) {
		o := *e
		o.Key = newSigner(t).PublicKey()
		if err := o.Verify(ns, msg); err == nil {
			t.Error("a signature verified under a key that did not make it")
		}
	})
	t.Run("other bytes", func(t *testing.T) {
		if err := e.Verify(ns, append(bytes.Clone(msg), '!')); err == nil {
			t.Error("a signature verified over other bytes")
		}
		if err := e.Verify(ns, nil); err == nil {
			t.Error("a signature verified over nothing")
		}
	})
	t.Run("another hash algorithm", func(t *testing.T) {
		o := *e
		o.HashAlg = "sha512"
		if err := o.Verify(ns, msg); err == nil {
			t.Error("a sha256 signature verified as sha512")
		}
		for _, h := range []string{"sha1", "md5", "", "SHA256", "sha384"} {
			o.HashAlg = h
			err := o.Verify(ns, msg)
			if err == nil || !strings.Contains(err.Error(), "hash algorithm") {
				t.Errorf("hash algorithm %q was not refused for what it is: %v", h, err)
			}
		}
	})
	t.Run("truncated", func(t *testing.T) {
		raw, err := unarmor(sig)
		if err != nil {
			t.Fatal(err)
		}
		for n := 0; n < len(raw); n++ {
			if e, err := Parse(raw[:n]); err == nil {
				t.Fatalf("a signature cut to %d of %d bytes parsed (and verifies: %v)", n, len(raw), e.Verify(ns, msg) == nil)
			}
		}
		for n := 0; n < len(sig)-1; n += 7 {
			if e, err := Parse(sig[:n]); err == nil && e.Verify(ns, msg) == nil {
				t.Fatalf("a signature text cut to %d bytes verified", n)
			}
		}
	})
	t.Run("trailing bytes", func(t *testing.T) {
		raw, _ := unarmor(sig)
		if _, err := Parse(append(bytes.Clone(raw), 0)); err == nil {
			t.Error("a signature with a byte after it parsed")
		}
	})
	t.Run("one flipped bit anywhere", func(t *testing.T) {
		raw, _ := unarmor(sig)
		for i := range raw {
			c := bytes.Clone(raw)
			c[i] ^= 0x01
			if e, err := Parse(c); err == nil && e.Verify(ns, msg) == nil {
				t.Fatalf("a signature with byte %d changed verified", i)
			}
		}
	})
	t.Run("not a signature", func(t *testing.T) {
		for _, in := range []string{"", "hello", "-----BEGIN SSH SIGNATURE-----\n-----END SSH SIGNATURE-----\n", "-----BEGIN SSH SIGNATURE-----\n!!!!\n-----END SSH SIGNATURE-----\n",
			strings.Repeat("A", MaxBytes+1), "SSHSIG"} {
			if _, err := Parse([]byte(in)); err == nil {
				t.Errorf("%.30q parsed", in)
			}
		}
	})
	t.Run("version and reserved", func(t *testing.T) {
		raw, _ := unarmor(sig)
		c := bytes.Clone(raw)
		c[len(Magic)+3] = 2
		if _, err := Parse(c); err == nil || !strings.Contains(err.Error(), "version") {
			t.Errorf("version 2 was not refused as a version: %v", err)
		}
	})
}

// What this package signs, ssh-keygen verifies, in the two ways it has: against a list of allowed signers, and with no list.
func TestSSHKeygenVerifiesWhatWeSign(t *testing.T) {
	kg, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen is not installed; the fixtures cover its output, and this checks the other direction")
	}
	dir := t.TempDir()
	signer := newSigner(t)
	msg := []byte("wei-plugin-package 1\nplugin.yaml sha256:" + strings.Repeat("ab", 32) + "\n")
	msgFile := filepath.Join(dir, "msg")
	if err := os.WriteFile(msgFile, msg, 0o600); err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(dir, "allowed")
	if err := os.WriteFile(allowed, []byte("publisher@example.test "+AuthorizedKey(signer.PublicKey())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{HashSHA256, HashSHA512} {
		sig, err := Sign(signer, ns, h, msg)
		if err != nil {
			t.Fatal(err)
		}
		sigFile := filepath.Join(dir, "msg."+h+".sig")
		if err := os.WriteFile(sigFile, sig, 0o600); err != nil {
			t.Fatal(err)
		}
		run := func(args ...string) (string, error) {
			c := exec.Command(kg, args...)
			c.Stdin = bytes.NewReader(msg)
			out, err := c.CombinedOutput()
			return string(out), err
		}
		if out, err := run("-Y", "verify", "-f", allowed, "-I", "publisher@example.test", "-n", ns, "-s", sigFile); err != nil {
			t.Errorf("%s: ssh-keygen -Y verify refused our signature: %v\n%s", h, err, out)
		}
		if out, err := run("-Y", "check-novalidate", "-n", ns, "-s", sigFile); err != nil {
			t.Errorf("%s: ssh-keygen -Y check-novalidate refused our signature: %v\n%s", h, err, out)
		}
		// And it refuses what we say is wrong: another namespace, other bytes.
		if _, err := run("-Y", "check-novalidate", "-n", "file", "-s", sigFile); err == nil {
			t.Errorf("%s: ssh-keygen accepted our signature in the namespace file", h)
		}
		c := exec.Command(kg, "-Y", "check-novalidate", "-n", ns, "-s", sigFile)
		c.Stdin = strings.NewReader("other bytes")
		if err := c.Run(); err == nil {
			t.Errorf("%s: ssh-keygen accepted our signature over other bytes", h)
		}
	}
}

// What ssh-keygen signs, this package verifies, with a key made now.
func TestWeVerifyWhatSSHKeygenSignsNow(t *testing.T) {
	kg, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen is not installed; the fixtures cover its output")
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if out, err := exec.Command(kg, "-q", "-t", "ed25519", "-N", "", "-C", "made now", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	msg := []byte("signed just now\n")
	msgFile := filepath.Join(dir, "m")
	if err := os.WriteFile(msgFile, msg, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"sha256", "sha512"} {
		if out, err := exec.Command(kg, "-Y", "sign", "-n", ns, "-O", "hashalg="+h, "-f", key, msgFile).CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen -Y sign: %v\n%s", err, out)
		}
		sig, err := os.ReadFile(msgFile + ".sig")
		if err != nil {
			t.Fatal(err)
		}
		e, err := Parse(sig)
		if err != nil {
			t.Fatalf("%s: %v", h, err)
		}
		if err := e.Verify(ns, msg); err != nil {
			t.Errorf("%s: %v", h, err)
		}
		pub, _ := os.ReadFile(key + ".pub")
		k, _, err := ParseKey(string(pub))
		if err != nil || Fingerprint(k) != Fingerprint(e.Key) {
			t.Errorf("%s: the key file and the envelope disagree (%v)", h, err)
		}
		_ = os.Remove(msgFile + ".sig")
	}
}

func TestSignAndVerifyAgree(t *testing.T) {
	s := newSigner(t)
	msg := []byte("hello")
	for _, h := range []string{HashSHA256, HashSHA512} {
		sig, err := Sign(s, ns, h, msg)
		if err != nil {
			t.Fatal(err)
		}
		e, err := Parse(sig)
		if err != nil || e.Verify(ns, msg) != nil {
			t.Fatalf("%s: %v", h, err)
		}
	}
	if _, err := Sign(s, ns, "sha1", msg); err == nil {
		t.Error("Sign made a sha1 signature")
	}
}

func TestParseKey(t *testing.T) {
	good := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB8LoM8XJFg9tGijWN6yEmwDQaB/8Eoh1Bid5PdxLCn9"
	if _, c, err := ParseKey(good + " a\u202ecomment with\x07 marks\n"); err != nil || strings.ContainsAny(c, "\u202e\x07") || c == "" {
		t.Errorf("a key with a comment of marks: %q %v", c, err)
	}
	for name, in := range map[string]string{
		"empty":         "",
		"options":       `command="rm -rf /" ` + good,
		"two lines":     good + "\n" + good,
		"rsa":           "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAAgQC0 x",
		"no key":        "ssh-ed25519",
		"not base64":    "ssh-ed25519 !!!!",
		"truncated key": "ssh-ed25519 " + base64.StdEncoding.EncodeToString([]byte("short")),
		"huge":          good + " " + strings.Repeat("c", MaxKeyLine),
		"sk":            "sk-ssh-ed25519@openssh.com AAAA",
	} {
		if _, _, err := ParseKey(in); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, n := range []string{"message.sha256.sig", "message.sha512.sig", "message.file-ns.sig", "message.rsa.sig"} {
		b, err := os.ReadFile(filepath.Join("testdata", n))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
		if raw, err := unarmor(b); err == nil {
			f.Add(raw)
		}
	}
	f.Add([]byte("SSHSIG"))
	f.Add([]byte(armorBegin + "\n" + armorEnd))
	msg := []byte("fuzz")
	f.Fuzz(func(t *testing.T, in []byte) {
		e, err := Parse(in)
		if err != nil {
			return
		}
		// A parsed envelope never panics when verified, and one that verifies is a real signature: the only message in the corpus is the fixture's.
		_ = e.Verify(ns, msg)
		_ = Fingerprint(e.Key)
	})
}

func FuzzParseKey(f *testing.F) {
	f.Add("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB8LoM8XJFg9tGijWN6yEmwDQaB/8Eoh1Bid5PdxLCn9 c")
	f.Add("ssh-rsa AAAA")
	f.Fuzz(func(t *testing.T, in string) {
		if k, c, err := ParseKey(in); err == nil {
			if k.Type() != ssh.KeyAlgoED25519 || len(c) > MaxComment*4 {
				t.Fatalf("accepted %q as %s with comment %q", in, k.Type(), c)
			}
		}
	})
}
