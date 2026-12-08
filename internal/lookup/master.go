// Package lookup implements the TUTK IOTC SDK 4.x device lookup: step 1, the
// master query (UDP 10240), of the three-step chain that tells a client a
// camera's LAN ip:port. The protocol follows the TUTK library shipped in the
// Wyze app (libIOTCAPIs.so).
package lookup

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"sync"
	"time"
)

// MasterHost is <region>-c-master-<realm>.iotcplatform.com for the Wyze
// license (region "all"). Port 10240.
const (
	MasterHost = "all-c-master-71m81mu43dc8pa21ddga.iotcplatform.com"
	MasterPort = 10240
	// Realm is the first 16 chars of the realm in the Wyze app's TUTK license.
	Realm = "71m81mu43dc8pa21"
)

// masterPEM is the RSA-2048 key compiled into libIOTCAPIs.so (file offset 0x45bc4).
const masterPEM = `-----BEGIN PUBLIC KEY-----
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAn8roKGV4ukAPhiOD+Asz
eCXWjBIycEIJplBpiDcNRzfoJLXwLXCYSYsH812HaD5NnzpH7jPh/FAORNXoBkGJ
dnje299ddL7CXU1bCasSAes6FXI1XlLsBOzEW2IdM9DCyhWBx9EUOCgYHA6A+KmG
msfVOXF5eNbT6Nk7fSjGrpRGj6wDuyyhrAPuLw+yMCsyoOVMlNpziBQJqcRO5xrP
3/xHsT9f5ww/udb4+fAIlrGwv4zAkg+D2mm353G9MFoQhvd+odoa8CVrGvsetXul
pfbMkBfvgKTj7UJRb78PJQJj9WmixJc7KDKgqJNGZ1tkMwWdFfYcZH3I3kmlu6mt
hwIDAQAB
-----END PUBLIC KEY-----`

var masterKey = sync.OnceValue(func() *rsa.PublicKey {
	blk, _ := pem.Decode([]byte(masterPEM))
	k, err := x509.ParsePKIXPublicKey(blk.Bytes)
	if err != nil {
		panic(err)
	}
	return k.(*rsa.PublicKey)
})

const (
	recMagic      = 0xcc51
	recVersion    = 2
	recTypeMaster = 1
	innerMagic    = 0x0204
	cmdQuery      = 0x100b
	cmdQueryReply = 0x100c
)

// MasterSession holds the client-chosen secrets of one master query. The
// master answers with AES-128-GCM under Key/IV, which it learns from the
// RSA-wrapped request; no account or device secret is involved.
type MasterSession struct {
	UID   string // 20 chars, upper-cased
	Index uint32 // client session slot, echoed in the reply header
	Nonce uint16 // non-zero, echoed at reply plaintext offset 16
	Key   [16]byte
	IV    [12]byte
}

func NewMasterSession(uid string, index uint32) (*MasterSession, error) {
	if len(uid) != 20 {
		return nil, errors.New("lookup: uid must be 20 chars")
	}
	s := &MasterSession{UID: strings.ToUpper(uid), Index: index}
	var n [2]byte
	for s.Nonce == 0 {
		if _, err := rand.Read(n[:]); err != nil {
			return nil, err
		}
		s.Nonce = binary.LittleEndian.Uint16(n[:])
	}
	if _, err := rand.Read(s.Key[:]); err != nil {
		return nil, err
	}
	if _, err := rand.Read(s.IV[:]); err != nil {
		return nil, err
	}
	return s, nil
}

// plaintext is the 88-byte inner 0x100b message.
func (s *MasterSession) plaintext() []byte {
	p := make([]byte, 88)
	binary.LittleEndian.PutUint16(p[0:], innerMagic)
	p[2] = 0x1d
	copy(p[4:], "\x48\x00\x00\x00\x0b\x10\x18\x00") // len 0x48, cmd 0x100b, 0x0018
	binary.LittleEndian.PutUint16(p[16:], s.Nonce)
	copy(p[20:], s.Key[:])
	copy(p[36:], s.IV[:])
	copy(p[48:], s.UID)
	copy(p[68:], Realm)
	p[84] = 6
	return p
}

func header(typ byte, bodyLen int, index uint32) []byte {
	h := make([]byte, 12)
	binary.LittleEndian.PutUint32(h[0:], recMagic)
	h[4], h[5] = recVersion, typ
	binary.LittleEndian.PutUint16(h[6:], uint16(bodyLen))
	binary.LittleEndian.PutUint32(h[8:], index)
	return h
}

// Request is the 268-byte datagram: header + raw (unpadded) RSA-2048 of the
// plaintext zero-filled to 256 bytes. crypto/rsa has no raw encrypt, so math/big.
func (s *MasterSession) Request() ([]byte, error) {
	k := masterKey()
	m := make([]byte, k.Size())
	copy(m, s.plaintext())
	mi := new(big.Int).SetBytes(m)
	if mi.Cmp(k.N) >= 0 {
		return nil, errors.New("lookup: message not below modulus")
	}
	c := new(big.Int).Exp(mi, big.NewInt(int64(k.E)), k.N).FillBytes(make([]byte, k.Size()))
	return append(header(recTypeMaster, len(c), s.Index), c...), nil
}

// P2PServer is one entry of the reply's type-9 TLV: where to run step 2, and
// the server's ECDH key material (92 bytes, probably a 91-byte P-256 SPKI + pad).
type P2PServer struct {
	Addr *net.UDPAddr
	Key  []byte
}

type MasterReply struct {
	Reflexive *net.UDPAddr // our address as the master saw it (INFERRED meaning)
	VPG       []byte       // type-1 TLV, 6 bytes
	Servers   []P2PServer
	Other     []TLV // TLVs of unknown type, kept for diagnosis
}

type TLV struct {
	Type byte
	Len  int
}

// sockaddr reads a 16-byte sockaddr_in as the SDK stores it: u16 family
// (host order, 2), u16 port (network order), 4-byte IPv4.
func sockaddr(b []byte) *net.UDPAddr {
	if len(b) < 8 || binary.LittleEndian.Uint16(b) != 2 {
		return nil
	}
	return &net.UDPAddr{IP: net.IPv4(b[4], b[5], b[6], b[7]), Port: int(binary.BigEndian.Uint16(b[2:]))}
}

// ParseReply authenticates and decodes a 0x100c reply.
func (s *MasterSession) ParseReply(b []byte) (*MasterReply, error) {
	if len(b) < 12+16+0x4c || binary.LittleEndian.Uint32(b) != recMagic || b[5] != recTypeMaster {
		return nil, errors.New("lookup: not a master record")
	}
	if int(binary.LittleEndian.Uint16(b[6:]))+12 != len(b) {
		return nil, errors.New("lookup: record length mismatch")
	}
	blk, _ := aes.NewCipher(s.Key[:])
	g, _ := cipher.NewGCM(blk)
	pt, err := g.Open(nil, s.IV[:], b[12:], b[:12])
	if err != nil {
		return nil, errors.New("lookup: GCM authentication failed")
	}
	if binary.LittleEndian.Uint16(pt) != innerMagic {
		return nil, errors.New("lookup: bad inner magic")
	}
	if c := binary.LittleEndian.Uint16(pt[8:]); c != cmdQueryReply {
		return nil, fmt.Errorf("lookup: unexpected cmd %#x", c)
	}
	if binary.LittleEndian.Uint16(pt[16:]) != s.Nonce {
		return nil, errors.New("lookup: nonce mismatch")
	}
	r := &MasterReply{Reflexive: sockaddr(pt[0x38:])}
	n := int(binary.LittleEndian.Uint16(pt[0x4a:]))
	o := 0x4c
	for i := 0; i < n; i++ {
		if o+4 > len(pt) {
			return nil, errors.New("lookup: TLV overrun")
		}
		typ, l := pt[o], int(binary.LittleEndian.Uint16(pt[o+2:]))
		v := pt[o+4:]
		if l > len(v) {
			return nil, errors.New("lookup: TLV overrun")
		}
		v = v[:l]
		switch typ {
		case 1:
			r.VPG = append([]byte{}, v...)
		case 9:
			for e := 0; e+108 <= len(v); e += 108 {
				r.Servers = append(r.Servers, P2PServer{Addr: sockaddr(v[e:]), Key: append([]byte{}, v[e+16:e+108]...)})
			}
		default:
			r.Other = append(r.Other, TLV{typ, l})
		}
		o += 4 + l
	}
	return r, nil
}

// QueryResult is the first valid reply to a fan-out query.
type QueryResult struct {
	Reply *MasterReply
	From  *net.UDPAddr
	RTT   time.Duration
}

// Query sends the request to every master address from one socket (as the app
// does) and returns the first reply that authenticates. Resends every 500 ms.
func Query(ctx context.Context, s *MasterSession, masters []*net.UDPAddr) (*QueryResult, error) {
	req, err := s.Request()
	if err != nil {
		return nil, err
	}
	c, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	known := map[string]bool{}
	for _, m := range masters {
		known[m.IP.String()] = true
	}
	t0 := time.Now()
	send := func() {
		for _, m := range masters {
			_, _ = c.WriteToUDP(req, m)
		}
	}
	send()
	buf := make([]byte, 2048)
	last := t0
	var lastErr error
	for ctx.Err() == nil {
		_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		n, from, err := c.ReadFromUDP(buf)
		if err != nil {
			if time.Since(last) >= 500*time.Millisecond {
				send()
				last = time.Now()
			}
			continue
		}
		if !known[from.IP.String()] { // the SDK also drops non-master sources
			continue
		}
		r, err := s.ParseReply(buf[:n])
		if err != nil {
			lastErr = err
			continue
		}
		return &QueryResult{Reply: r, From: from, RTT: time.Since(t0)}, nil
	}
	if lastErr != nil {
		return nil, fmt.Errorf("lookup: no valid master reply (last: %w)", lastErr)
	}
	return nil, errors.New("lookup: no master reply")
}

// ResolveMasters returns MasterHost's IPv4 addresses on port 10240.
func ResolveMasters(ctx context.Context) ([]*net.UDPAddr, error) {
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", MasterHost)
	if err != nil {
		return nil, err
	}
	out := make([]*net.UDPAddr, 0, len(ips))
	for _, ip := range ips {
		out = append(out, &net.UDPAddr{IP: ip, Port: MasterPort})
	}
	return out, nil
}
