package lookup

// Steps 2 and 3 of the lookup: an ECDH
// handshake with a P2P server (cmd 0x217 -> 0x218, which yields a token), then
// a connect request (0x240 -> 0x30d) whose reply carries the camera addresses.

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

const (
	recTypeInit    = 2
	recTypeInitAck = 3
	recTypeP2P     = 4
	cmdInit        = 0x217
	cmdInitAck     = 0x218
	cmdConnect     = 0x240
	cmdPeers       = 0x30d
)

// P2PSession is one client's conversation with one P2P server.
type P2PSession struct {
	UID     string // upper-cased, 20 chars
	Index   uint32
	Nonce2  uint16
	AuthKey [8]byte
	ConnID  [8]byte // echoed by the server at inner 0x78; low 32 bits non-zero
	IV      [12]byte
	priv    *ecdh.PrivateKey
	spki    []byte // 91-byte client SPKI
	aead    cipher.AEAD
	Token   uint32 // from the 0x218 reply
	haveTok bool
}

// NewP2PSession derives the AES key from the server's SPKI (the 92-byte value
// from the master reply; trailing pad ignored).
func NewP2PSession(uid string, index uint32, authKey string, serverKey []byte) (*P2PSession, error) {
	if len(uid) != 20 {
		return nil, errors.New("lookup: uid must be 20 chars")
	}
	if len(authKey) != 8 {
		return nil, errors.New("lookup: authKey must be 8 chars")
	}
	if len(serverKey) < 91 {
		return nil, errors.New("lookup: short server key")
	}
	pub, err := x509.ParsePKIXPublicKey(serverKey[:91])
	if err != nil {
		return nil, fmt.Errorf("lookup: server key: %w", err)
	}
	spub, err := toECDH(pub)
	if err != nil {
		return nil, err
	}
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := priv.ECDH(spub)
	if err != nil {
		return nil, err
	}
	spki, err := x509.MarshalPKIXPublicKey(priv.PublicKey())
	if err != nil || len(spki) != 91 {
		return nil, errors.New("lookup: client spki")
	}
	s := &P2PSession{UID: strings.ToUpper(uid), Index: index, priv: priv, spki: spki}
	copy(s.AuthKey[:], authKey)
	if err := s.randomize(); err != nil {
		return nil, err
	}
	blk, _ := aes.NewCipher(shared[:16])
	s.aead, _ = cipher.NewGCM(blk)
	return s, nil
}

func (s *P2PSession) randomize() error {
	var b [2]byte
	for s.Nonce2 == 0 {
		if _, err := rand.Read(b[:]); err != nil {
			return err
		}
		s.Nonce2 = binary.LittleEndian.Uint16(b[:])
	}
	for binary.LittleEndian.Uint32(s.ConnID[4:]) == 0 {
		if _, err := rand.Read(s.ConnID[:]); err != nil {
			return err
		}
	}
	_, err := rand.Read(s.IV[:])
	return err
}

// InitRequest is the 184-byte type-2 record.
func (s *P2PSession) InitRequest() []byte {
	body := make([]byte, 52)
	binary.LittleEndian.PutUint16(body[0:], innerMagic)
	body[2] = 0x1d
	binary.LittleEndian.PutUint32(body[4:], 0x24)
	binary.LittleEndian.PutUint16(body[8:], cmdInit)
	binary.LittleEndian.PutUint32(body[10:], 0x24)
	binary.LittleEndian.PutUint16(body[16:], s.Nonce2)
	copy(body[20:], s.UID)
	copy(body[44:], s.AuthKey[:])
	rec := header(recTypeInit, 184-12, s.Index)
	rec = append(rec, s.IV[:]...)
	rec = append(rec, s.spki...)
	rec = append(rec, 0) // pad to 0x74
	return s.aead.Seal(rec, s.IV[:], body, rec[:0x74])
}

// ParseInitReply checks a type-3/0x218 reply and stores the server token.
func (s *P2PSession) ParseInitReply(b []byte) error {
	if len(b) != 100 || binary.LittleEndian.Uint32(b) != recMagic || b[5] != recTypeInitAck {
		return errors.New("lookup: not a 0x218 record")
	}
	pt, err := s.aead.Open(nil, s.IV[:], b[12:], b[:12])
	if err != nil {
		return errors.New("lookup: 0x218 GCM authentication failed")
	}
	if binary.LittleEndian.Uint16(pt) != innerMagic || binary.LittleEndian.Uint16(pt[4:]) != 0x38 ||
		binary.LittleEndian.Uint16(pt[8:]) != cmdInitAck {
		return errors.New("lookup: bad 0x218 inner header")
	}
	if binary.LittleEndian.Uint16(pt[0x10:]) != s.Nonce2 {
		return errors.New("lookup: 0x218 nonce mismatch")
	}
	if string(pt[0x18:0x18+20]) != s.UID {
		return errors.New("lookup: 0x218 uid mismatch")
	}
	s.Token = binary.LittleEndian.Uint32(pt[0x14:])
	s.haveTok = true
	return nil
}

// ConnectRequest is the 320-byte type-4/0x240 record. Local
// network info (0x24..0x64) is left zero, as the SDK does when it has none.
func (s *P2PSession) ConnectRequest(natType uint32) []byte {
	pt := make([]byte, 0x120)
	binary.LittleEndian.PutUint16(pt[0:], innerMagic)
	pt[2] = 0x1d
	copy(pt[4:], "\x10\x01\x00\x00\x40\x02\x34\x00") // len 0x110, cmd 0x240, 0x34
	copy(pt[16:], s.UID)
	copy(pt[0x64:], s.ConnID[:])
	binary.LittleEndian.PutUint32(pt[0x6c:], natType)
	copy(pt[0x110:], s.AuthKey[:])
	rec := header(recTypeP2P, 4+0x120+16, s.Index)
	rec = binary.LittleEndian.AppendUint32(rec, s.Token)
	return s.aead.Seal(rec, s.IV[:], pt, rec[:16])
}

// Peers is the decoded 0x30d reply: candidate camera addresses.
type Peers struct {
	First, Second *net.UDPAddr // inner +0x28, +0x38
	Extra         []*net.UDPAddr
	NatType       uint32
}

// LAN returns the first RFC1918 candidate, or nil.
func (p *Peers) LAN() *net.UDPAddr {
	for _, a := range append([]*net.UDPAddr{p.First, p.Second}, p.Extra...) {
		if a != nil && a.Port != 0 && a.IP.IsPrivate() {
			return a
		}
	}
	return nil
}

// ParsePeers checks a type-4/0x30d reply.
func (s *P2PSession) ParsePeers(b []byte) (*Peers, error) {
	if len(b) != 344 || binary.LittleEndian.Uint32(b) != recMagic || b[5] != recTypeP2P {
		return nil, errors.New("lookup: not a 0x30d record")
	}
	// Type 4: the token is cleartext at 12; AAD = header+token.
	if binary.LittleEndian.Uint32(b[12:]) != s.Token {
		return nil, errors.New("lookup: 0x30d token mismatch")
	}
	in, err := s.aead.Open(nil, s.IV[:], b[16:], b[:16])
	if err != nil {
		return nil, errors.New("lookup: 0x30d GCM authentication failed")
	}
	if binary.LittleEndian.Uint16(in) != innerMagic || binary.LittleEndian.Uint16(in[4:]) != 0x128 ||
		binary.LittleEndian.Uint16(in[8:]) != cmdPeers {
		return nil, errors.New("lookup: bad 0x30d inner header")
	}
	if binary.LittleEndian.Uint16(in[0x10:]) != s.Nonce2 {
		return nil, errors.New("lookup: 0x30d nonce mismatch")
	}
	p := &Peers{First: sockaddr(in[0x28:]), Second: sockaddr(in[0x38:]), NatType: binary.LittleEndian.Uint32(in[0x80:])}
	for o := 0x88; o+16 <= 0x108; o += 16 {
		port := binary.BigEndian.Uint16(in[o+2:])
		if port == 0 {
			continue
		}
		p.Extra = append(p.Extra, &net.UDPAddr{IP: net.IPv4(in[o+4], in[o+5], in[o+6], in[o+7]), Port: int(port)})
	}
	return p, nil
}

// Resolve runs steps 2 and 3 against one P2P server and returns the peers.
// It resends each request every 500 ms until ctx ends.
func Resolve(ctx context.Context, s *P2PSession, server *net.UDPAddr, natType uint32) (*Peers, error) {
	c, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	req := s.InitRequest()
	buf := make([]byte, 2048)
	var last time.Time
	var lastErr error
	for ctx.Err() == nil {
		if time.Since(last) >= 500*time.Millisecond {
			_, _ = c.WriteToUDP(req, server)
			last = time.Now()
		}
		_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		n, from, err := c.ReadFromUDP(buf)
		if err != nil || !from.IP.Equal(server.IP) {
			continue
		}
		b := buf[:n]
		if len(b) < 12 || binary.LittleEndian.Uint32(b) != recMagic {
			continue
		}
		switch b[5] {
		case recTypeInitAck:
			if s.haveTok {
				continue
			}
			if err := s.ParseInitReply(b); err != nil {
				lastErr = err
				continue
			}
			req = s.ConnectRequest(natType)
			last = time.Time{}
		case recTypeP2P:
			p, err := s.ParsePeers(b)
			if err != nil {
				lastErr = err
				continue
			}
			return p, nil
		}
	}
	if lastErr != nil {
		return nil, fmt.Errorf("lookup: no peers (token=%v, last: %w)", s.haveTok, lastErr)
	}
	return nil, fmt.Errorf("lookup: no peers (token=%v)", s.haveTok)
}

func toECDH(pub any) (*ecdh.PublicKey, error) {
	k, ok := pub.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("lookup: server key is not ECDSA")
	}
	return k.ECDH()
}
