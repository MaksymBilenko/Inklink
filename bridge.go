package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const maxPrinters = 32

type capabilities struct {
	Model   string          `json:"model"`
	Formats []string        `json:"formats"`
	Color   bool            `json:"color"`
	Duplex  bool            `json:"duplex"`
	State   string          `json:"state"`
	Convert bool            `json:"convert"`
	Details *printerDetails `json:"details,omitempty"`
	raster  *rasterMode
	urf     string
	version uint16
}

func (c capabilities) compatible() bool {
	return slices.Contains(c.Formats, "application/pdf") || slices.Contains(c.Formats, "image/urf")
}

type printer struct {
	capabilities
	ID       string    `json:"id"`
	URI      string    `json:"uri"`
	Name     string    `json:"name"`
	Source   string    `json:"source"`
	Enabled  bool      `json:"enabled"`
	Error    string    `json:"error,omitempty"`
	Checked  time.Time `json:"checked"`
	lastSeen time.Time
	checking bool
}

func (p printer) shared() bool { return p.Enabled && p.Error == "" && p.compatible() }
func (p printer) path() string { return "/ipp/" + p.ID }
func (p printer) uuid() string {
	s := sha256.Sum256([]byte("inklink:" + p.URI))
	s[6] = s[6]&15 | 0x50
	s[8] = s[8]&63 | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", s[:4], s[4:6], s[6:8], s[8:10], s[10:16])
}

func shortLabel(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	for i, r := range s {
		if i+len(string(r)) > limit {
			return s[:i]
		}
	}
	return s
}

type preference struct {
	Manual  bool `json:"manual"`
	Enabled bool `json:"enabled"`
}

type activity struct {
	Time   time.Time `json:"time"`
	Name   string    `json:"name"`
	Result string    `json:"result"`
	OK     bool      `json:"ok"`
}

type bridge struct {
	network
	admin                 netip.Addr
	auto                  bool
	stateFile             string
	mu                    sync.Mutex
	printers              map[string]*printer
	prefs                 map[string]preference
	recent                []activity
	scan, browse, changed chan struct{}
	probes                chan *printer
	streams               chan struct{}
}

func newBridge(n network, auto bool, file string, fixed []string) (*bridge, error) {
	b := &bridge{network: n, auto: auto, stateFile: file, printers: map[string]*printer{}, prefs: map[string]preference{},
		scan: make(chan struct{}, 1), browse: make(chan struct{}, 1), changed: make(chan struct{}, 1), probes: make(chan *printer, maxPrinters), streams: make(chan struct{}, 6)}
	if file != "" {
		data, err := os.ReadFile(file)
		if err == nil {
			if err := json.Unmarshal(data, &b.prefs); err != nil || b.prefs == nil {
				return nil, fmt.Errorf("invalid preferences in %s", file)
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	for _, raw := range fixed {
		uri, err := n.endpoint(raw, true)
		if err != nil {
			return nil, err
		}
		if err = b.add(uri, "fixed"); err != nil {
			return nil, err
		}
	}
	for uri, pref := range b.prefs {
		if !pref.Manual {
			continue
		}
		if valid, err := n.endpoint(uri, false); err != nil || valid != uri {
			log.Printf("skipping saved printer outside LAN: %s", uri)
			continue
		}
		if err := b.add(uri, "manual"); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func notify(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func printerID(uri string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(uri)))[:12] }

// add and schedule are called with the registry locked or during initialization.
func (b *bridge) add(uri, source string) error {
	id := printerID(uri)
	if p := b.printers[id]; p != nil {
		p.lastSeen = time.Now()
		return nil
	}
	if len(b.printers) >= maxPrinters {
		return errors.New("printer limit reached")
	}
	enabled := b.auto || source != "bonjour"
	if pref, ok := b.prefs[uri]; ok {
		enabled = pref.Enabled
	}
	p := &printer{URI: uri, Name: strings.TrimPrefix(uri, "ipp://"), ID: id, Enabled: enabled, Source: source, lastSeen: time.Now()}
	b.printers[id] = p
	b.schedule(p)
	return nil
}

func (b *bridge) schedule(p *printer) {
	if p.checking {
		return
	}
	select {
	case b.probes <- p:
		p.checking = true
	default:
	}
}

func (b *bridge) monitor(ctx context.Context) {
	for range 3 {
		go b.worker(ctx)
	}
	tick := time.NewTicker(60 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-b.scan:
		}
		notify(b.browse)
		b.mu.Lock()
		for id, p := range b.printers {
			if p.Source == "bonjour" && p.Error != "" && time.Since(p.lastSeen) > 5*time.Minute {
				delete(b.printers, id)
				continue
			}
			b.schedule(p)
		}
		b.mu.Unlock()
	}
}

func (b *bridge) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case p := <-b.probes:
			probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			caps, err := probe(probeCtx, p.URI)
			cancel()
			b.mu.Lock()
			if b.printers[p.ID] == p {
				p.checking = false
				p.Checked = time.Now()
				if err != nil {
					p.Error = err.Error()
					p.Details = nil // Never present old tray or supply readings as current.
				} else {
					p.Error = ""
					p.capabilities = caps
					p.Name = shortLabel(caps.Model, 46) + " (Inklink " + p.ID[:4] + ")"
				}
				notify(b.changed)
			}
			b.mu.Unlock()
		}
	}
}

func (b *bridge) snapshot() []printer {
	b.mu.Lock()
	defer b.mu.Unlock()
	list := make([]printer, 0, len(b.printers))
	for _, p := range b.printers {
		list = append(list, *p)
	}
	slices.SortFunc(list, func(a, b printer) int { return strings.Compare(a.Name, b.Name) })
	return list
}

func (b *bridge) record(p printer, ok bool, result string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.recent = append([]activity{{time.Now(), p.Name, result, ok}}, b.recent...)
	if len(b.recent) > 12 {
		b.recent = b.recent[:12]
	}
}

func (b *bridge) save(prefs map[string]preference) error {
	if b.stateFile == "" {
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(b.stateFile), ".inklink-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(prefs)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), b.stateFile)
}

func (b *bridge) change(action, id, raw string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if action == "scan" {
		notify(b.scan)
		return nil
	}
	var uri string
	p := b.printers[id]
	switch action {
	case "add":
		var err error
		uri, err = b.endpoint(raw, false)
		if err != nil {
			return err
		}
		if b.printers[printerID(uri)] != nil {
			return errors.New("printer already listed")
		}
		if len(b.printers) >= maxPrinters {
			return errors.New("printer limit reached")
		}
	case "enable", "disable", "remove":
		if p == nil {
			return errors.New("printer not found")
		}
		if action == "remove" && p.Source != "manual" {
			return errors.New("only manual printers can be removed")
		}
		uri = p.URI
	default:
		return errors.New("unknown action")
	}
	next := maps.Clone(b.prefs)
	if action == "remove" {
		delete(next, uri)
	} else {
		next[uri] = preference{Manual: action == "add" || p.Source == "manual", Enabled: action != "disable"}
	}
	if err := b.save(next); err != nil {
		log.Printf("save preferences: %v", err)
		return errors.New("cannot save preferences; check storage permissions")
	}
	b.prefs = next
	switch action {
	case "remove":
		delete(b.printers, id)
	case "enable", "disable":
		p.Enabled = action == "enable"
		if p.Enabled {
			b.schedule(p)
		}
	case "add":
		return b.add(uri, "manual")
	}
	notify(b.changed)
	return nil
}
