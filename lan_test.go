//go:build integration

package main

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	ipp "github.com/OpenPrinting/goipp"
	"github.com/miekg/dns"
)

// Run with `make test-lan` in a fresh Linux network namespace. A virtual
// printer and Bonjour client share one end of a veth, Inklink uses the other.
func TestVirtualLAN(t *testing.T) {
	n, err := selectNetwork("lan", 8631)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := net.InterfaceByName("phone")
	if err != nil {
		t.Fatal(err)
	}
	addr := netip.MustParsePrefix("192.168.10.2/24")
	if n.lan != lan.lan {
		t.Fatal("wrong namespace")
	}
	device, err := listenBonjour(network{peer, addr, 9631})
	if err != nil {
		t.Fatal(err)
	}
	defer device.close()
	client, err := net.Listen("tcp4", "192.168.10.2:9631")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	go http.Serve(client, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request ipp.Message
		if err := request.Decode(r.Body); err != nil || r.URL.Path != "/ipp/test" {
			t.Error("bad probe", err, r.URL)
			return
		}
		response := ipp.NewResponse(request.Version, ipp.StatusOk, request.RequestID)
		language(response)
		response.Printer.Add(attr("printer-name", ipp.TagName, "Office Laser"))
		response.Printer.Add(attr("document-format-supported", ipp.TagMimeType, "image/urf"))
		response.Printer.Add(attr("urf-supported", ipp.TagKeyword, "W8"))
		writeIPP(w, response)
	}))
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	messages := make(chan packet, 8)
	go device.read(ctx, messages)
	b, err := newBridge(n, true, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	md, err := listenBonjour(n)
	if err != nil {
		t.Fatal(err)
	}
	defer md.close()
	go b.monitor(ctx)
	go md.run(ctx, b)
	defer func() { stop(); <-md.done }()
	wait := func(label string, match func(*dns.Msg) bool) {
		t.Helper()
		for {
			select {
			case <-ctx.Done():
				t.Fatalf("timeout waiting for %s; printers: %+v", label, b.snapshot())
			case pkt := <-messages:
				if match(&pkt.msg) {
					return
				}
			}
		}
	}
	wait("printer browse", func(m *dns.Msg) bool {
		return !m.Response && matches(m.Question, &dns.RR_Header{Name: ippService, Rrtype: dns.TypePTR})
	})
	p := printer{ID: "test", Name: "Office Laser", capabilities: capabilities{Formats: []string{"image/urf"}}}
	rrs := device.records(p, 120)
	rrs[3].(*dns.TXT).Txt = []string{"rp=ipp/test"}
	device.send(&dns.Msg{MsgHdr: dns.MsgHdr{Response: true, Authoritative: true}, Answer: rrs}, multicast)
	announcement := func(m *dns.Msg) bool {
		for _, rr := range m.Answer {
			if rr.Header().Name == airprintService && rr.Header().Ttl > 0 {
				return true
			}
		}
		return false
	}
	wait("AirPrint announcement", announcement)
	ps := b.snapshot()
	if len(ps) != 1 || !ps[0].shared() {
		t.Fatal(ps)
	}
	device.query(airprintService, dns.TypePTR)
	wait("iPhone browse response", func(m *dns.Msg) bool {
		var txt, srv, host bool
		for _, rr := range m.Answer {
			switch v := rr.(type) {
			case *dns.TXT:
				txt = slices.Contains(v.Txt, "rp="+strings.TrimPrefix(ps[0].path(), "/")) && slices.Contains(v.Txt, "URF=W8")
			case *dns.SRV:
				srv = v.Port == 8631 && v.Target == n.hostname()+"."
			case *dns.A:
				host = v.A.String() == "192.168.10.1"
			}
		}
		return announcement(m) && txt && srv && host
	})
	if err := b.change("disable", ps[0].ID, ""); err != nil {
		t.Fatal(err)
	}
	wait("goodbye", func(m *dns.Msg) bool {
		for _, rr := range m.Answer {
			if rr.Header().Name == airprintService && rr.Header().Ttl == 0 {
				return true
			}
		}
		return false
	})
}
