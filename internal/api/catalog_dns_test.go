package api

import (
	"context"
	"encoding/binary"
	"net"
	"testing"
	"time"
)

// fakeDNS answers A queries with 127.0.0.1, AAAA queries with no records and
// never answers TXT queries: the network from defect D1, where the DNS server
// does not reply to grpc-go's "_grpc_config.<host>" TXT lookup.
func fakeDNS(t *testing.T) (addr string) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if resp := dnsReply(buf[:n]); resp != nil {
				pc.WriteTo(resp, from)
			}
		}
	}()
	return pc.LocalAddr().String()
}

func dnsReply(q []byte) []byte {
	const (
		typeA   = 1
		typeTXT = 16
	)
	if len(q) < 12 {
		return nil
	}
	i := 12 // skip header, walk the QNAME labels
	for i < len(q) && q[i] != 0 {
		i += int(q[i]) + 1
	}
	if i+5 > len(q) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(q[i+1:])
	if qtype == typeTXT {
		return nil // the D1 network: TXT query times out
	}
	question := q[12 : i+5]
	resp := append([]byte{}, q[:2]...)          // same ID
	resp = append(resp, 0x81, 0x80)             // response, RD, RA, NOERROR
	resp = append(resp, 0, 1, 0, 0, 0, 0, 0, 0) // QD=1, AN/NS/AR set below
	resp = append(resp, question...)
	if qtype == typeA {
		binary.BigEndian.PutUint16(resp[6:], 1) // AN=1
		resp = append(resp,
			0xC0, 0x0C, // name: pointer to the question
			0, typeA, 0, 1, // type A, class IN
			0, 0, 0, 60, // TTL
			0, 4, 127, 0, 0, 1)
	}
	return resp
}

// D1 regression: the first call through a host name must not wait for the
// service-config TXT lookup. Before the fix it spent its whole deadline in name
// resolution and returned 503 (DeadlineExceeded).
func TestDialCatalogSkipsTXTLookup(t *testing.T) {
	addr, _ := startStub(t, &stubServer{})
	_, port, _ := net.SplitHostPort(addr)
	target := "dns://" + fakeDNS(t) + "/catalog.test:" + port

	c := dialT(t, target, time.Second)
	start := time.Now()
	m, err := c.Get(context.Background(), "one-piece")
	if err != nil {
		t.Fatalf("first call via host name failed after %v: %v", time.Since(start), err)
	}
	if m.Title != "One Piece" {
		t.Fatalf("got %+v", m)
	}
}
