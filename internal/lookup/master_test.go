package lookup

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"math/big"
	"testing"
)

const testUID = "ABCDEFGHJKLMNPRSTUVW" // 20 chars, not a real camera

func TestMasterPlaintextLayout(t *testing.T) {
	s, err := NewMasterSession("abcdefghjklmnprstuvw", 2)
	if err != nil {
		t.Fatal(err)
	}
	p := s.plaintext()
	if len(p) != 88 {
		t.Fatalf("len %d", len(p))
	}
	if binary.LittleEndian.Uint16(p[0:]) != 0x0204 || p[2] != 0x1d {
		t.Fatalf("inner magic/version wrong: % x", p[0:4])
	}
	if got := p[4:12]; string(got) != "\x48\x00\x00\x00\x0b\x10\x18\x00" {
		t.Fatalf("const @4 = % x", got)
	}
	if binary.LittleEndian.Uint16(p[16:]) != s.Nonce || s.Nonce == 0 {
		t.Fatal("nonce not at 16 or zero")
	}
	if string(p[20:36]) != string(s.Key[:]) || string(p[36:48]) != string(s.IV[:]) {
		t.Fatal("key/iv placement")
	}
	if string(p[48:68]) != testUID {
		t.Fatalf("uid not upper-cased at 48: %q", p[48:68])
	}
	if string(p[68:84]) != Realm {
		t.Fatal("realm at 68")
	}
	if p[84] != 6 || p[85] != 0 {
		t.Fatal("tail bytes")
	}
}

func TestMasterRequestEnvelope(t *testing.T) {
	s, _ := NewMasterSession(testUID, 2)
	req, err := s.Request()
	if err != nil {
		t.Fatal(err)
	}
	if len(req) != 268 {
		t.Fatalf("len %d", len(req))
	}
	if string(req[0:6]) != "\x51\xcc\x00\x00\x02\x01" || binary.LittleEndian.Uint16(req[6:]) != 256 ||
		binary.LittleEndian.Uint32(req[8:]) != 2 {
		t.Fatalf("header % x", req[:12])
	}
	// Raw RSA: c == (plaintext88 || 0^168)^e mod n.
	m := make([]byte, 256)
	copy(m, s.plaintext())
	want := new(big.Int).Exp(new(big.Int).SetBytes(m), big.NewInt(int64(masterKey().E)), masterKey().N)
	if new(big.Int).SetBytes(req[12:]).Cmp(want) != 0 {
		t.Fatal("rsa body mismatch")
	}
}

// buildReply makes a 0x100c reply the way the master would, so the parser and
// the GCM framing are tested without network access.
func buildReply(t *testing.T, s *MasterSession, nonce uint16, servers int) []byte {
	pt := make([]byte, 422)
	binary.LittleEndian.PutUint16(pt[0:], 0x0204)
	binary.LittleEndian.PutUint16(pt[4:], 422-16)
	binary.LittleEndian.PutUint16(pt[8:], 0x100c)
	binary.LittleEndian.PutUint16(pt[16:], nonce)
	copy(pt[0x14:], testUID)
	pt[0x38], pt[0x3a], pt[0x3b] = 2, 0x30, 0x39 // reflexive: AF_INET, port 12345
	copy(pt[0x3c:], []byte{203, 0, 113, 7})
	binary.LittleEndian.PutUint16(pt[0x4a:], 2)
	o := 0x4c
	pt[o] = 1
	binary.LittleEndian.PutUint16(pt[o+2:], 6)
	o += 4 + 6
	pt[o] = 9
	binary.LittleEndian.PutUint16(pt[o+2:], uint16(108*servers))
	o += 4
	for i := 0; i < servers; i++ {
		e := pt[o+i*108:]
		e[0], e[2], e[3] = 2, 0x0d, 0x96 // AF_INET, port 3478
		copy(e[4:], []byte{198, 51, 100, byte(10 + i)})
		copy(e[16:], "\x30\x59\x30\x13")
	}
	hdr := []byte{0x51, 0xcc, 0, 0, 2, 1, 0, 0, 0, 0, 0, 0}
	binary.LittleEndian.PutUint16(hdr[6:], 422+16)
	binary.LittleEndian.PutUint32(hdr[8:], s.Index)
	blk, _ := aes.NewCipher(s.Key[:])
	g, _ := cipher.NewGCM(blk)
	return g.Seal(append([]byte{}, hdr...), s.IV[:], pt, hdr)
}

func TestParseMasterReply(t *testing.T) {
	s, _ := NewMasterSession(testUID, 1)
	r, err := s.ParseReply(buildReply(t, s, s.Nonce, 3))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Servers) != 3 || r.Servers[2].Addr.String() != "198.51.100.12:3478" {
		t.Fatalf("servers %+v", r.Servers)
	}
	if len(r.Servers[0].Key) != 92 {
		t.Fatalf("server key len %d", len(r.Servers[0].Key))
	}
	if r.Reflexive == nil || r.Reflexive.String() != "203.0.113.7:12345" {
		t.Fatalf("reflexive %v", r.Reflexive)
	}
	if len(r.VPG) != 6 {
		t.Fatal("vpg tlv")
	}
}

func TestParseMasterReplyRejects(t *testing.T) {
	s, _ := NewMasterSession(testUID, 1)
	if _, err := s.ParseReply(buildReply(t, s, s.Nonce+1, 1)); err == nil {
		t.Fatal("wrong nonce accepted")
	}
	bad := buildReply(t, s, s.Nonce, 1)
	bad[100] ^= 1
	if _, err := s.ParseReply(bad); err == nil {
		t.Fatal("tampered reply accepted")
	}
}
