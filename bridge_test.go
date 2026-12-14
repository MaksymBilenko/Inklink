package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ipp "github.com/OpenPrinting/goipp"
	"github.com/miekg/dns"
)

var lan = network{&net.Interface{Name: "lan"}, netip.MustParsePrefix("192.168.10.1/24"), 8631}

func TestPreferences(t *testing.T) {
	file := filepath.Join(t.TempDir(), "printers.json")
	load := func() *bridge {
		b, err := newBridge(lan, false, file, nil)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := load()
	for _, invalid := range []string{"192.168.10.1", "127.0.0.1", "http://192.168.10.44", "10.0.0.1", "ipp://example.net:631", "ipp://user:pass@192.168.10.5", "192.168.10.4:70000", "192.168.10.22:9100"} {
		if err := b.change("add", "", invalid); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
	if err := b.change("add", "", "192.168.10.22"); err != nil {
		t.Fatal(err)
	}
	p := load().snapshot()[0]
	if p.URI != "ipp://192.168.10.22:631/ipp/print" || !p.Enabled {
		t.Fatal(p)
	}
	if err := b.change("disable", p.ID, ""); err != nil || load().snapshot()[0].Enabled {
		t.Fatal("disable failed", err)
	}
	if err := b.change("remove", p.ID, ""); err != nil || len(load().snapshot()) != 0 {
		t.Fatal("remove failed", err)
	}
	b.stateFile = filepath.Join(t.TempDir(), "missing", "state.json")
	if err := b.change("add", "", "192.168.10.55"); err == nil || len(b.snapshot()) != 0 {
		t.Fatal("failed save changed registry")
	}
}

func TestDiscoveryAndAdvertisement(t *testing.T) {
	b, _ := newBridge(lan, true, "", nil)
	d := newDiscovery()
	var asked []string
	receive := func(rr ...dns.RR) {
		t.Helper()
		msg := dns.Msg{Answer: rr, Compress: true}
		wire, err := msg.Pack()
		if err != nil {
			t.Fatal(err)
		}
		var decoded dns.Msg
		if err = decoded.Unpack(wire); err != nil {
			t.Fatal(err)
		}
		d.receive(&decoded, b, func(name string, types ...uint16) { asked = append(asked, name) })
	}
	p := printer{ID: "123456", Name: "Laser 1.0 (Inklink 1234)", URI: "ipp://192.168.10.3:631/ipp/print", capabilities: capabilities{Model: "Laser 1.0", Formats: []string{"image/urf"}, urf: "W8,RS600"}}
	records := lan.records(p, 120)
	if records[1].Header().Name != airprintService || records[2].(*dns.SRV).Port != 8631 || !slices.Contains(records[3].(*dns.TXT).Txt, "URF=W8,RS600") {
		t.Fatal(records)
	}
	// Even a different instance of this bridge must not get shared again.
	records[4].(*dns.A).A = net.IPv4(192, 168, 10, 5)
	receive(records...)
	if len(b.printers) != 0 {
		t.Fatal("recursive discovery")
	}
	h := func(owner string, typ uint16) dns.RR_Header {
		return dns.RR_Header{Name: owner, Rrtype: typ, Ttl: 60, Class: 1}
	}
	const name = "Printer._ipp._tcp.local."
	receive(&dns.PTR{Hdr: h(ippService, dns.TypePTR), Ptr: name})
	receive(&dns.SRV{Hdr: h(name, dns.TypeSRV), Target: "Print.local.", Port: 631}, &dns.TXT{Hdr: h(name, dns.TypeTXT), Txt: []string{"RP=/printers/office"}})
	if !slices.Equal(asked, []string{strings.ToLower(name), "print.local."}) {
		t.Fatal(asked)
	}
	receive(&dns.A{Hdr: h("print.local.", dns.TypeA), A: net.IPv4(192, 168, 10, 9)})
	if ps := b.snapshot(); len(ps) != 1 || ps[0].URI != "ipp://192.168.10.9:631/printers/office" || !ps[0].Enabled || ps[0].shared() {
		t.Fatal(ps)
	}
}

func TestBrowserSecurity(t *testing.T) {
	b, _ := newBridge(lan, true, "", nil)
	b.admin = netip.MustParseAddr("192.168.10.11")
	for _, tc := range []struct {
		host, peer, origin string
		status             int
	}{
		{lan.address(), "192.168.10.11:1234", "", 204},
		{lan.address(), "192.168.11.11:1234", "", 403},
		{lan.address(), "192.168.10.12:1234", "", 403},
		{"example.net", "192.168.10.11:1234", "", 403},
		{lan.address(), "192.168.10.11:1234", "https://example.net", 403},
	} {
		r := httptest.NewRequest("POST", "http://"+tc.host+"/api/printers", strings.NewReader(`{"action":"scan"}`))
		r.RemoteAddr = tc.peer
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		b.handler().ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("%+v: %d", tc, w.Code)
		}
	}
}

func urfPage(color bool) []byte {
	h := make([]byte, 32)
	h[0] = 8
	if color {
		h[0], h[1] = 24, 1
	}
	binary.BigEndian.PutUint32(h[12:], 3)
	binary.BigEndian.PutUint32(h[16:], 2)
	binary.BigEndian.PutUint32(h[20:], 300)
	if color {
		return append(h, 1, 2, 100, 110, 120)
	} // two identical rows of three identical pixels
	return append(h, 0, 254, 1, 2, 3, 0, 128) // three literal pixels, then a white row
}

func TestRaster(t *testing.T) {
	data := append([]byte("UNIRAST\x00\x00\x00\x00\x02"), urfPage(false)...)
	data = append(data, urfPage(true)...)
	mode := &rasterMode{[]uint32{300}, true}
	r, err := newRasterReader(bytes.NewReader(data), mode)
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 4+1796*2+12 || string(out[:13]) != "RaS2PwgRaster" || !bytes.Equal(out[1800:1807], data[44:51]) || !bytes.Equal(out[1807+1796:], data[len(data)-5:]) {
		t.Fatal("incorrect page framing")
	}
	if binary.BigEndian.Uint32(out[1807+400:]) != 19 || binary.BigEndian.Uint32(out[1807+392:]) != 9 {
		t.Fatal("wrong color space or row size")
	}
	for _, bad := range [][]byte{data[:32], data[:len(data)-1], data[:51], append(slices.Clone(data[:44]), 0, 4, 0)} {
		r, err := newRasterReader(bytes.NewReader(bad), mode)
		if err == nil {
			_, err = io.ReadAll(r)
		}
		if !errors.Is(err, errRaster) {
			t.Fatal("accepted invalid raster")
		}
	}
}

func TestPrintThroughBridge(t *testing.T) {
	pdf := bytes.Repeat([]byte("%PDF-1.6\n\x00\xff"), 20000)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m ipp.Message
		if err := m.Decode(r.Body); err != nil {
			t.Error(err)
			return
		}
		target := "ipp://" + r.Host + "/printers/test"
		if r.URL.Path != "/printers/test" || m.Version != 0x0101 {
			t.Error("incorrect upstream target or version", r.URL, m.Version)
		}
		if ipp.Op(m.Code) != ipp.OpGetJobAttributes && first(m.Operation, "printer-uri") != target {
			t.Error("wrong printer-uri")
		}
		reply := ipp.NewResponse(m.Version, ipp.StatusOk, m.RequestID)
		language(reply)
		switch ipp.Op(m.Code) {
		case ipp.OpGetPrinterAttributes:
			reply.Printer.Add(attr("printer-uri-supported", ipp.TagURI, target))
			reply.Printer.Add(ipp.MakeAttr("document-format-supported", ipp.TagMimeType, ipp.String("application/pdf"), ipp.String("image/pwg-raster")))
			reply.Printer.Add(attr("pwg-raster-document-type-supported", ipp.TagKeyword, "sgray_8"))
			reply.Printer.Add(ipp.MakeAttr("pwg-raster-document-resolution-supported", ipp.TagResolution, ipp.Resolution{Xres: 300, Yres: 300, Units: ipp.UnitsDpi}))
		case ipp.OpPrintJob:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			switch first(m.Operation, "document-format") {
			case "application/pdf":
				if !bytes.Equal(body, pdf) || r.ContentLength < 0 {
					t.Error("PDF or size not preserved")
				}
			case "image/pwg-raster":
				if !bytes.HasPrefix(body, []byte("RaS2PwgRaster")) {
					t.Error("missing PWG header")
				}
			default:
				t.Error("unexpected format")
			}
			reply.Job.Add(attr("job-uri", ipp.TagURI, "ipp://"+r.Host+"/jobs/42"))
		case ipp.OpGetJobAttributes:
			if first(m.Operation, "job-uri") != "ipp://"+r.Host+"/jobs/42" {
				t.Error("wrong upstream job-uri")
			}
		default:
			t.Error("unexpected operation")
		}
		writeIPP(w, reply)
	}))
	defer server.Close()
	uri := "ipp" + strings.TrimPrefix(server.URL, "http") + "/printers/test"
	b, err := newBridge(lan, true, "", []string{uri})
	if err != nil {
		t.Fatal(err)
	}
	p := b.printers[printerID(uri)]
	p.capabilities, err = probe(t.Context(), uri)
	if err != nil || !p.Convert {
		t.Fatal(p, err)
	}
	public := "ipp://" + lan.address() + p.path()
	post := func(op ipp.Op, uri, format string, body []byte) *ipp.Message {
		t.Helper()
		m := ipp.NewRequest(0x0200, op, 51)
		language(m)
		key := "printer-uri"
		if op == ipp.OpGetJobAttributes {
			key = "job-uri"
		}
		m.Operation.Add(attr(key, ipp.TagURI, uri))
		if format != "" {
			m.Operation.Add(attr("document-format", ipp.TagMimeType, format))
		}
		wire, err := m.EncodeBytes()
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "http"+strings.TrimPrefix(uri, "ipp"), bytes.NewReader(append(wire, body...)))
		r.Header.Set("Content-Type", ipp.ContentType)
		r.RemoteAddr = "192.168.10.20:4433"
		w := httptest.NewRecorder()
		b.handler().ServeHTTP(w, r)
		var reply ipp.Message
		if err := reply.Decode(w.Body); err != nil || reply.RequestID != 51 || reply.Version != 0x0200 {
			t.Fatal(w.Code, err, reply)
		}
		return &reply
	}
	attrs := post(ipp.OpGetPrinterAttributes, public, "", nil).Printer
	if !slices.Contains(values(attrs, "document-format-supported"), "image/urf") || first(attrs, "printer-uri-supported") != public || !slices.Contains(values(attrs, "urf-supported"), "RS300") {
		t.Fatal(attrs)
	}
	job := post(ipp.OpPrintJob, public, "application/pdf", pdf)
	jobURI := first(job.Job, "job-uri")
	if jobURI != public+"/job/jobs/42" {
		t.Fatal(jobURI)
	}
	if post(ipp.OpGetJobAttributes, jobURI, "", nil).Code != 0 {
		t.Fatal("job lookup failed")
	}
	if post(ipp.OpPrintJob, public, "image/urf", append([]byte("UNIRAST\x00\x00\x00\x00\x01"), urfPage(false)...)).Code != 0 {
		t.Fatal("URF submission failed")
	}
	if post(ipp.OpPausePrinter, public, "", nil).Code != ipp.Code(ipp.StatusErrorOperationNotSupported) {
		t.Fatal("allowed admin operation")
	}
	if len(b.recent) != 2 {
		t.Fatal(b.recent)
	}
}
