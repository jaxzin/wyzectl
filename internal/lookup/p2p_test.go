package lookup

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/x509"
	"encoding/binary"
	"net"
	"testing"
	"time"
)

// fakeServer plays the P2P server: it owns a P-256 key, derives the AES key
// from the client SPKI in the 0x217 record, and answers 0x218 then 0x30d.
type fakeServer struct {
	priv   *ecdh.PrivateKey
	spki   []byte // 92 bytes as in the master TLV (91 + pad)
	token  uint32
	aead   cipher.AEAD
	iv     []byte
	nonce2 uint16
}

func newFakeServer(t *testing.T) *fakeServer {
	priv, _ := ecdh.P256().GenerateKey(rand.Reader)
	spki, err := x509.MarshalPKIXPublicKey(priv.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	return &fakeServer{priv: priv, spki: append(spki, 0), token: 0xa1b2c3d4}
}

func (f *fakeServer) handleInit(t *testing.T, rec []byte) []byte {
	t.Helper()
	if len(rec) != 184 || binary.LittleEndian.Uint16(rec[6:]) != 0xac || rec[5] != 2 {
		t.Fatalf("0x217 envelope: len %d hdr % x", len(rec), rec[:12])
	}
	f.iv = append([]byte{}, rec[12:24]...)
	pub, err := x509.ParsePKIXPublicKey(rec[24:115])
	if err != nil {
		t.Fatalf("client spki: %v", err)
	}
	cpub, _ := toECDH(pub)
	shared, _ := f.priv.ECDH(cpub)
	blk, _ := aes.NewCipher(shared[:16])
	f.aead, _ = cipher.NewGCM(blk)
	body, err := f.aead.Open(nil, f.iv, rec[116:], rec[:0x74])
	if err != nil {
		t.Fatalf("0x217 GCM: %v", err)
	}
	if len(body) != 52 || binary.LittleEndian.Uint16(body[8:]) != 0x217 || string(body[20:40]) != testUID ||
		string(body[44:52]) != "AbCd9Z12" {
		t.Fatalf("0x217 body % x", body)
	}
	pt := make([]byte, 0x48)
	binary.LittleEndian.PutUint16(pt[0:], 0x204)
	binary.LittleEndian.PutUint16(pt[4:], 0x38)
	binary.LittleEndian.PutUint16(pt[8:], 0x218)
	copy(pt[0x10:], body[16:18])
	binary.LittleEndian.PutUint32(pt[0x14:], f.token)
	copy(pt[0x18:], testUID)
	hdr := header(3, 0x48+16, binary.LittleEndian.Uint32(rec[8:]))
	return f.aead.Seal(hdr, f.iv, pt, hdr)
}

func (f *fakeServer) handleConnect(t *testing.T, rec []byte) []byte {
	t.Helper()
	if len(rec) != 320 || string(rec[:8]) != "\x51\xcc\x00\x00\x02\x04\x34\x01" {
		t.Fatalf("0x240 envelope: len %d hdr % x", len(rec), rec[:12])
	}
	if binary.LittleEndian.Uint32(rec[12:]) != f.token {
		t.Fatal("0x240 token not in clear at 12")
	}
	pt, err := f.aead.Open(nil, f.iv, rec[16:], rec[:16])
	if err != nil {
		t.Fatalf("0x240 GCM: %v", err)
	}
	if len(pt) != 0x120 || binary.LittleEndian.Uint16(pt[8:]) != 0x240 || string(pt[16:36]) != testUID ||
		string(pt[0x110:0x118]) != "AbCd9Z12" || binary.LittleEndian.Uint32(pt[0x68:]) == 0 {
		t.Fatalf("0x240 plaintext bad")
	}
	in := make([]byte, 0x138)
	binary.LittleEndian.PutUint16(in[0:], 0x204)
	binary.LittleEndian.PutUint16(in[4:], 0x128)
	binary.LittleEndian.PutUint16(in[8:], 0x30d)
	// nonce2 echo: the 0x240 plaintext does not carry it, so the test hands it over
	binary.LittleEndian.PutUint16(in[0x10:], f.nonce2)
	copy(in[0x14:], testUID)
	in[0x28], in[0x2a], in[0x2b] = 2, 0xec, 0x15 // 203.0.113.9:60437
	copy(in[0x2c:], []byte{203, 0, 113, 9})
	in[0x38], in[0x3a], in[0x3b] = 2, 0xec, 0x15 // 172.16.0.3:60437
	copy(in[0x3c:], []byte{172, 16, 0, 3})
	copy(in[0x78:], pt[0x64:0x6c])
	hdr := binary.LittleEndian.AppendUint32(header(4, 4+len(in)+16, binary.LittleEndian.Uint32(rec[8:])), f.token)
	return f.aead.Seal(hdr, f.iv, in, hdr)
}

func (f *fakeServer) setNonce(n uint16) { f.nonce2 = n }

func TestP2PRoundTrip(t *testing.T) {
	srv := newFakeServer(t)
	s, err := NewP2PSession("abcdefghjklmnprstuvw", 1, "AbCd9Z12", srv.spki)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ParseInitReply(srv.handleInit(t, s.InitRequest())); err != nil {
		t.Fatal(err)
	}
	if s.Token != srv.token {
		t.Fatalf("token %#x", s.Token)
	}
	srv.setNonce(s.Nonce2)
	p, err := s.ParsePeers(srv.handleConnect(t, s.ConnectRequest(0)))
	if err != nil {
		t.Fatal(err)
	}
	if p.First.String() != "203.0.113.9:60437" || p.LAN().String() != "172.16.0.3:60437" {
		t.Fatalf("peers %v %v", p.First, p.LAN())
	}
}

func TestP2PRejectsWrongNonce(t *testing.T) {
	srv := newFakeServer(t)
	s, _ := NewP2PSession(testUID, 1, "AbCd9Z12", srv.spki)
	if err := s.ParseInitReply(srv.handleInit(t, s.InitRequest())); err != nil {
		t.Fatal(err)
	}
	srv.setNonce(s.Nonce2 + 1)
	if _, err := s.ParsePeers(srv.handleConnect(t, s.ConnectRequest(0))); err == nil {
		t.Fatal("wrong nonce accepted")
	}
}

// TestResolveOverUDP runs the whole exchange through a real loopback socket.
func TestResolveOverUDP(t *testing.T) {
	srv := newFakeServer(t)
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	s, _ := NewP2PSession(testUID, 1, "AbCd9Z12", srv.spki)
	srv.setNonce(s.Nonce2)
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := pc.ReadFromUDP(buf)
			if err != nil {
				return
			}
			switch buf[5] {
			case 2:
				_, _ = pc.WriteToUDP(srv.handleInit(t, buf[:n]), from)
			case 4:
				_, _ = pc.WriteToUDP(srv.handleConnect(t, buf[:n]), from)
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	p, err := Resolve(ctx, s, pc.LocalAddr().(*net.UDPAddr), 0)
	if err != nil {
		t.Fatal(err)
	}
	if p.LAN().Port != 60437 {
		t.Fatalf("lan %v", p.LAN())
	}
}
