// Link handshake. Layout follows the public protocol documentation; the
// capability helpers and reply parsing were checked against
// spice-native/src/engine/link.rs.
//
// Ported in part from github.com/hyecompany/ararat-web (Apache-2.0),
// Copyright (C) 2026 Hye Hosting LLC & Hye Ararat contributors.
package spice

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"encoding/asn1"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
)

// CapWords builds a capability bit set from bit numbers.
func CapWords(bits ...int) []uint32 {
	max := -1
	for _, b := range bits {
		if b > max {
			max = b
		}
	}
	if max < 0 {
		return nil
	}
	w := make([]uint32, max/32+1)
	for _, b := range bits {
		w[b/32] |= 1 << (b % 32)
	}
	return w
}

// HasCap reports whether bit is set in words.
func HasCap(words []uint32, bit int) bool {
	if bit < 0 || bit/32 >= len(words) {
		return false
	}
	return words[bit/32]&(1<<(bit%32)) != 0
}

// LinkMess is the client's link message (channel, caps).
type LinkMess struct {
	ConnectionID uint32
	ChannelType  uint8
	ChannelID    uint8
	CommonCaps   []uint32
	ChannelCaps  []uint32
}

// LinkReply is the server's link reply.
type LinkReply struct {
	Error       uint32
	PubKey      []byte // 162 bytes, SubjectPublicKeyInfo
	CommonCaps  []uint32
	ChannelCaps []uint32
}

func linkHeader(size int) []byte {
	b := make([]byte, 0, LinkHeaderLen)
	b = binary.LittleEndian.AppendUint32(b, Magic)
	b = binary.LittleEndian.AppendUint32(b, VersionMajor)
	b = binary.LittleEndian.AppendUint32(b, VersionMinor)
	return binary.LittleEndian.AppendUint32(b, uint32(size))
}

// Encode returns link header followed by the link message.
func (m LinkMess) Encode() []byte {
	var w Writer
	w.U32(m.ConnectionID)
	w.U8(m.ChannelType)
	w.U8(m.ChannelID)
	w.U32(uint32(len(m.CommonCaps)))
	w.U32(uint32(len(m.ChannelCaps)))
	w.U32(18)
	for _, c := range m.CommonCaps {
		w.U32(c)
	}
	for _, c := range m.ChannelCaps {
		w.U32(c)
	}
	return append(linkHeader(len(w.B)), w.B...)
}

// Encode returns link header followed by the link reply.
func (m LinkReply) Encode() []byte {
	var w Writer
	w.U32(m.Error)
	pk := make([]byte, PubKeyBytes)
	copy(pk, m.PubKey)
	w.Bytes(pk)
	w.U32(uint32(len(m.CommonCaps)))
	w.U32(uint32(len(m.ChannelCaps)))
	w.U32(uint32(4 + PubKeyBytes + 12))
	for _, c := range m.CommonCaps {
		w.U32(c)
	}
	for _, c := range m.ChannelCaps {
		w.U32(c)
	}
	return append(linkHeader(len(w.B)), w.B...)
}

// ParseLinkHeader checks the 16 byte link header and returns the body size.
func ParseLinkHeader(b []byte) (size int, err error) {
	if len(b) < LinkHeaderLen {
		return 0, ErrShort
	}
	if binary.LittleEndian.Uint32(b) != Magic {
		return 0, errors.New("spice: bad link magic")
	}
	if v := binary.LittleEndian.Uint32(b[4:]); v != VersionMajor {
		return 0, fmt.Errorf("spice: unsupported protocol major version %d", v)
	}
	n := binary.LittleEndian.Uint32(b[12:])
	if n > MaxLinkMessage {
		return 0, ErrTooLarge
	}
	return int(n), nil
}

func readCaps(body []byte, off, nCommon, nChan uint32) (common, channel []uint32, err error) {
	if nCommon > MaxCaps || nChan > MaxCaps {
		return nil, nil, ErrTooLarge
	}
	total := uint64(nCommon) + uint64(nChan)
	if uint64(off) > uint64(len(body)) || uint64(off)+total*4 > uint64(len(body)) {
		return nil, nil, ErrShort
	}
	rd := NewReader(body[off:])
	for i := uint32(0); i < nCommon; i++ {
		common = append(common, rd.U32())
	}
	for i := uint32(0); i < nChan; i++ {
		channel = append(channel, rd.U32())
	}
	return common, channel, rd.Err()
}

// DecodeLinkMess decodes the body (without the 16 byte header).
func DecodeLinkMess(body []byte) (LinkMess, error) {
	r := NewReader(body)
	var m LinkMess
	m.ConnectionID = r.U32()
	m.ChannelType = r.U8()
	m.ChannelID = r.U8()
	nc, nch, off := r.U32(), r.U32(), r.U32()
	if r.Err() != nil {
		return m, r.Err()
	}
	var err error
	m.CommonCaps, m.ChannelCaps, err = readCaps(body, off, nc, nch)
	return m, err
}

// DecodeLinkReply decodes the body (without the 16 byte header).
func DecodeLinkReply(body []byte) (LinkReply, error) {
	r := NewReader(body)
	var m LinkReply
	m.Error = r.U32()
	m.PubKey = append([]byte(nil), r.Bytes(PubKeyBytes)...)
	nc, nch, off := r.U32(), r.U32(), r.U32()
	if r.Err() != nil {
		return m, r.Err()
	}
	var err error
	m.CommonCaps, m.ChannelCaps, err = readCaps(body, off, nc, nch)
	return m, err
}

// ReadLinkMess reads and decodes a client link message from rd, returning
// also the raw bytes read (so that a proxy can forward them).
func ReadLinkMess(rd io.Reader) (LinkMess, []byte, error) {
	hdr := make([]byte, LinkHeaderLen)
	if _, err := io.ReadFull(rd, hdr); err != nil {
		return LinkMess{}, nil, err
	}
	n, err := ParseLinkHeader(hdr)
	if err != nil {
		return LinkMess{}, hdr, err
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(rd, body); err != nil {
		return LinkMess{}, nil, err
	}
	raw := append(hdr, body...)
	m, err := DecodeLinkMess(body)
	return m, raw, err
}

// ReadLinkReply reads and decodes a server link reply from rd.
func ReadLinkReply(rd io.Reader) (LinkReply, error) {
	hdr := make([]byte, LinkHeaderLen)
	if _, err := io.ReadFull(rd, hdr); err != nil {
		return LinkReply{}, err
	}
	n, err := ParseLinkHeader(hdr)
	if err != nil {
		return LinkReply{}, err
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(rd, body); err != nil {
		return LinkReply{}, err
	}
	return DecodeLinkReply(body)
}

// EncryptTicket encrypts a ticket (password) with the server's public key
// (RSA-OAEP, SHA-1), padded to TicketBytes. QEMU runs with disable-ticketing
// and ignores the value, but the bytes must be a valid ciphertext.
// The key is parsed here (SubjectPublicKeyInfo) so that the wasm client does
// not need crypto/x509 and, through it, crypto/tls and net/http.
func EncryptTicket(pubDER []byte, password string) ([]byte, error) {
	pub, err := parseRSAPublicKey(pubDER)
	if err != nil {
		return nil, err
	}
	return rsa.EncryptOAEP(sha1.New(), rand.Reader, pub, []byte(password+"\x00"), nil)
}

func parseRSAPublicKey(der []byte) (*rsa.PublicKey, error) {
	var spki struct {
		Algorithm asn1.RawValue
		PublicKey asn1.BitString
	}
	if rest, err := asn1.Unmarshal(der, &spki); err != nil || len(rest) != 0 {
		return nil, errors.New("spice: bad server public key")
	}
	var k struct {
		N *big.Int
		E int
	}
	if rest, err := asn1.Unmarshal(spki.PublicKey.RightAlign(), &k); err != nil || len(rest) != 0 || k.N == nil || k.N.Sign() <= 0 {
		return nil, errors.New("spice: bad server public key")
	}
	if k.N.BitLen() < 512 || k.N.BitLen() > 4096 || k.E < 3 {
		return nil, errors.New("spice: unsupported server key size")
	}
	return &rsa.PublicKey{N: k.N, E: k.E}, nil
}
