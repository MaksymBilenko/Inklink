package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/net/ipv4"
)

const (
	ippService      = "_ipp._tcp.local."
	airprintService = "_universal._sub." + ippService
	serviceTypes    = "_services._dns-sd._udp.local."
	flush           = 1 << 15
)

var multicast = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

type bonjour struct {
	network
	conn *ipv4.PacketConn
	done chan struct{}
}

func listenBonjour(n network) (*bonjour, error) {
	c, err := net.ListenMulticastUDP("udp4", n.iface, multicast)
	if err != nil {
		return nil, err
	}
	pc := ipv4.NewPacketConn(c)
	if err = pc.SetMulticastTTL(255); err == nil {
		err = pc.SetTTL(255)
	}
	if err == nil {
		err = pc.SetControlMessage(ipv4.FlagInterface, true)
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return &bonjour{n, pc, make(chan struct{})}, nil
}
func (md *bonjour) close() { md.conn.Close() }

func instance(p printer) string {
	// Use the same escaping as the DNS decoder (including literal dots in model names).
	var wire [256]byte
	name := strings.NewReplacer(`\`, `\\`, `.`, `\.`).Replace(p.Name) + "." + ippService
	_, err := dns.PackDomainName(name, wire[:], 0, nil, false)
	if err != nil {
		return p.ID + "." + ippService
	}
	result, _, _ := dns.UnpackDomainName(wire[:], 0)
	return result
}

func (n network) records(p printer, ttl uint32) []dns.RR {
	host := n.hostname() + "."
	name := instance(p)
	hdr := func(owner string, t uint16) dns.RR_Header {
		h := dns.RR_Header{Name: owner, Rrtype: t, Class: dns.ClassINET, Ttl: ttl}
		if t != dns.TypePTR {
			h.Class |= flush
		}
		return h
	}
	urf := p.urf
	if urf == "" || len(urf) > 250 {
		urf = "none"
	}
	flag := func(v bool) string {
		if v {
			return "T"
		}
		return "F"
	}
	txt := []string{"txtvers=1", "qtotal=1", "rp=" + strings.TrimPrefix(p.path(), "/"), "ty=" + shortLabel(p.Model, 100), "product=(" + shortLabel(p.Model, 100) + ")",
		"pdl=" + strings.Join(p.Formats, ","), "URF=" + urf, "Color=" + flag(p.Color), "Duplex=" + flag(p.Duplex), "UUID=" + p.uuid(), "adminurl=http://" + n.address() + "/", "Inklink=1"}
	rrs := []dns.RR{
		&dns.PTR{Hdr: hdr(ippService, dns.TypePTR), Ptr: name},
		&dns.PTR{Hdr: hdr(airprintService, dns.TypePTR), Ptr: name},
		&dns.SRV{Hdr: hdr(name, dns.TypeSRV), Port: uint16(n.port), Target: host},
		&dns.TXT{Hdr: hdr(name, dns.TypeTXT), Txt: txt},
	}
	// The A record is shared by all queues, so never withdraw it with one printer.
	if ttl != 0 {
		rrs = append(rrs, &dns.A{Hdr: hdr(host, dns.TypeA), A: net.IP(n.lan.Addr().AsSlice())})
	}
	return rrs
}

func (md *bonjour) send(m *dns.Msg, to net.Addr) {
	m.Compress = true
	data, err := m.Pack()
	if err == nil {
		_, err = md.conn.WriteTo(data, nil, to)
	}
	if err != nil {
		log.Printf("mDNS send: %v", err)
	}
}

func (md *bonjour) query(name string, types ...uint16) {
	q := new(dns.Msg)
	for _, t := range types {
		q.Question = append(q.Question, dns.Question{Name: name, Qtype: t, Qclass: dns.ClassINET})
	}
	md.send(q, multicast)
}

func (md *bonjour) announce(p printer, ttl uint32) {
	md.send(&dns.Msg{MsgHdr: dns.MsgHdr{Response: true, Authoritative: true}, Answer: md.records(p, ttl)}, multicast)
}

func (md *bonjour) answer(query *dns.Msg, source *net.UDPAddr, published map[string]printer) {
	if len(published) == 0 {
		return
	}
	legacy := source.Port != 5353
	to := multicast
	for _, q := range query.Question {
		if legacy || q.Qclass&flush != 0 {
			to = source
		}
	}
	answer := func(records []dns.RR) {
		m := &dns.Msg{MsgHdr: dns.MsgHdr{Response: true, Authoritative: true}, Answer: records}
		if legacy {
			m.Id = query.Id
			m.Question = query.Question
			for _, rr := range records {
				rr.Header().Class = dns.ClassINET
				rr.Header().Ttl = 10
			}
		}
		md.send(m, to)
	}
	for _, q := range query.Question {
		if strings.EqualFold(q.Name, serviceTypes) {
			answer([]dns.RR{&dns.PTR{Hdr: dns.RR_Header{Name: serviceTypes, Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120}, Ptr: ippService}})
			break
		}
	}
	for _, p := range published {
		records := md.records(p, 120)
		for _, rr := range records {
			if matches(query.Question, rr.Header()) {
				answer(records)
				break
			}
		}
	}
}

func matches(qs []dns.Question, h *dns.RR_Header) bool {
	for _, q := range qs {
		if (q.Qtype == h.Rrtype || q.Qtype == dns.TypeANY) && strings.EqualFold(q.Name, h.Name) {
			return true
		}
	}
	return false
}

// Printers often send the PTR, SRV/TXT and A records in separate packets.
// Keep a bounded cache for one browse round and explicitly ask for missing records.
type service struct {
	host, rp         string
	port             uint16
	txt, bridge      bool
	asked, askedHost time.Time
}
type discovery struct {
	services  map[string]*service
	addresses map[string]string
}

func newDiscovery() discovery { return discovery{map[string]*service{}, map[string]string{}} }

func (d discovery) receive(m *dns.Msg, b *bridge, query func(string, ...uint16)) {
	for _, rr := range append(m.Answer, m.Extra...) {
		if rr.Header().Ttl == 0 {
			continue
		}
		name := strings.ToLower(rr.Header().Name)
		switch r := rr.(type) {
		case *dns.A:
			if len(d.addresses) < 256 {
				d.addresses[name] = r.A.String()
			}
			continue
		case *dns.PTR:
			if name != ippService {
				continue
			}
			name = strings.ToLower(r.Ptr)
		case *dns.SRV, *dns.TXT:
		default:
			continue
		}
		if !strings.HasSuffix(name, "."+ippService) {
			continue
		}
		s := d.services[name]
		if s == nil {
			if len(d.services) >= maxPrinters*2 {
				continue
			}
			s = &service{}
			d.services[name] = s
		}
		switch r := rr.(type) {
		case *dns.SRV:
			s.host = strings.ToLower(r.Target)
			s.port = r.Port
		case *dns.TXT:
			s.txt = true
			for _, entry := range r.Txt {
				key, v, _ := strings.Cut(entry, "=")
				switch strings.ToLower(key) {
				case "rp":
					s.rp = v
				case "inklink":
					s.bridge = true
				}
			}
		}
	}
	for name, s := range d.services {
		if s.bridge {
			continue
		}
		addr := d.addresses[s.host]
		if s.host == "" || !s.txt || addr == "" {
			if (s.host == "" || !s.txt) && time.Since(s.asked) >= time.Second {
				s.asked = time.Now()
				query(name, dns.TypeSRV, dns.TypeTXT)
			}
			if s.host != "" && addr == "" && time.Since(s.askedHost) >= time.Second {
				s.askedHost = time.Now()
				query(s.host, dns.TypeA)
			}
			continue
		}
		rp := s.rp
		if rp == "" {
			rp = "ipp/print"
		}
		uri, err := b.endpoint(fmt.Sprintf("ipp://%s:%d/%s", addr, s.port, strings.TrimLeft(rp, "/")), false)
		if err == nil {
			b.mu.Lock()
			_ = b.add(uri, "bonjour")
			b.mu.Unlock()
		}
		delete(d.services, name)
	}
}

type packet struct {
	msg    dns.Msg
	source *net.UDPAddr
}

func (md *bonjour) read(ctx context.Context, in chan<- packet) {
	buf := make([]byte, 9000)
	for {
		n, cm, src, err := md.conn.ReadFrom(buf)
		if err != nil {
			return
		}
		peer := src.(*net.UDPAddr)
		ip, ok := netip.AddrFromSlice(peer.IP)
		if !ok || !md.local(ip.Unmap()) || (cm != nil && cm.IfIndex != md.iface.Index) {
			continue
		}
		var m dns.Msg
		if m.Unpack(buf[:n]) != nil || m.Opcode != dns.OpcodeQuery {
			continue
		}
		select {
		case in <- packet{m, peer}:
		case <-ctx.Done():
			return
		}
	}
}

func (md *bonjour) run(ctx context.Context, b *bridge) {
	defer close(md.done)
	in := make(chan packet, 8)
	go md.read(ctx, in)
	d := newDiscovery()
	published := map[string]printer{}
	md.query(ippService, dns.TypePTR)
	repeat := time.NewTimer(time.Second)
	defer repeat.Stop()
	for {
		select {
		case <-ctx.Done():
			for _, p := range published {
				md.announce(p, 0)
			}
			return
		case <-b.browse:
			d = newDiscovery()
			md.query(ippService, dns.TypePTR)
		case <-repeat.C:
			if len(published) == 0 {
				md.query(ippService, dns.TypePTR)
			}
			for _, p := range published {
				md.announce(p, 120)
			}
		case <-b.changed:
			next := map[string]printer{}
			for _, p := range b.snapshot() {
				if p.shared() {
					next[p.ID] = p
				}
			}
			for id, old := range published {
				if next[id].Name != old.Name {
					md.announce(old, 0)
				}
			}
			for id, p := range next {
				if old := published[id]; old.Name != p.Name || !old.Checked.Equal(p.Checked) {
					md.announce(p, 120)
					repeat.Reset(time.Second)
				}
			}
			published = next
		case pkt := <-in:
			if pkt.msg.Response {
				if pkt.source.Port == 5353 {
					d.receive(&pkt.msg, b, md.query)
				}
			} else {
				md.answer(&pkt.msg, pkt.source, published)
			}
		}
	}
}
