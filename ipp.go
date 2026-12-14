package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	ipp "github.com/OpenPrinting/goipp"
)

var client = &http.Client{
	Timeout:       10 * time.Minute,
	Transport:     &http.Transport{MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 60 * time.Second, DisableCompression: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func attr(name string, tag ipp.Tag, value string) ipp.Attribute {
	return ipp.MakeAttr(name, tag, ipp.String(value))
}

func language(m *ipp.Message) {
	m.Operation.Add(attr("attributes-charset", ipp.TagCharset, "utf-8"))
	m.Operation.Add(attr("attributes-natural-language", ipp.TagLanguage, "en"))
}

func lookup(attrs ipp.Attributes, name string) ipp.Values {
	for _, a := range attrs {
		if a.Name == name {
			return a.Values
		}
	}
	return nil
}

func values(attrs ipp.Attributes, name string) []string {
	var vs []string
	for _, v := range lookup(attrs, name) {
		switch value := v.V.(type) {
		case ipp.Void: // unknown, no-value, unsupported
			continue
		case ipp.TextWithLang:
			vs = append(vs, value.Text)
		case ipp.Binary:
			// IPP tray and supply octet strings are text, not hex dumps.
			vs = append(vs, string(value))
		default:
			vs = append(vs, value.String())
		}
	}
	return vs
}

func first(attrs ipp.Attributes, name string) string {
	if vs := values(attrs, name); len(vs) > 0 {
		return vs[0]
	}
	return ""
}

func printerAttributes(ctx context.Context, uri string, extra []string) (*ipp.Message, error) {
	m := ipp.NewRequest(0x0101, ipp.OpGetPrinterAttributes, 1)
	language(m)
	m.Operation.Add(attr("printer-uri", ipp.TagURI, uri))
	wanted := attr("requested-attributes", ipp.TagKeyword, "printer-make-and-model")
	base := []string{"printer-name", "printer-state", "document-format-supported", "color-supported", "sides-supported", "urf-supported", "ipp-versions-supported", "operations-supported", "pwg-raster-document-type-supported", "pwg-raster-document-resolution-supported", "pwg-raster-document-sheet-back"}
	for _, key := range append(base, extra...) {
		wanted.Values.Add(ipp.TagKeyword, ipp.String(key))
	}
	m.Operation.Add(wanted)
	return exchange(ctx, uri, m, nil, 0)
}

func probe(ctx context.Context, uri string) (capabilities, error) {
	var c capabilities
	res, err := printerAttributes(ctx, uri, detailAttributes)
	// Some older printers reject an entire query for an unknown attribute.
	// Preserve basic printing and discovery if the extended query fails.
	if ctx.Err() == nil && (err != nil || res.Code >= 0x100 || len(lookup(res.Printer, "document-format-supported")) == 0) {
		res, err = printerAttributes(ctx, uri, nil)
	}
	if err != nil {
		return c, err
	}
	if res.Code >= 0x100 {
		return c, errors.New(ipp.Status(res.Code).String())
	}
	a := res.Printer
	c.Details = readDetails(a)
	c.Model = first(a, "printer-make-and-model")
	if c.Model == "" {
		c.Model = first(a, "printer-name")
	}
	if c.Model == "" {
		c.Model = "IPP Printer"
	}
	c.Color = first(a, "color-supported") == "true"
	c.Duplex = slices.Contains(values(a, "sides-supported"), "two-sided-long-edge")
	c.State = map[string]string{"3": "Ready", "4": "Printing", "5": "Stopped"}[first(a, "printer-state")]
	if c.State == "" {
		c.State = "Online"
	}
	c.version = 0x0101
	for _, v := range values(a, "ipp-versions-supported") {
		switch v {
		case "2.0", "2.1", "2.2":
			c.version = 0x0200
		}
	}
	formats := values(a, "document-format-supported")
	for _, f := range []string{"application/pdf", "image/urf", "image/jpeg", "image/pwg-raster", "image/png"} {
		if slices.Contains(formats, f) {
			c.Formats = append(c.Formats, f)
		}
	}
	if slices.Contains(c.Formats, "image/urf") {
		c.urf = strings.Join(values(a, "urf-supported"), ",")
	} else if slices.Contains(c.Formats, "image/pwg-raster") {
		c.offerRaster(a)
	}
	if ops := values(a, "operations-supported"); len(ops) > 0 && !slices.Contains(ops, "2") && !(slices.Contains(ops, "5") && slices.Contains(ops, "6")) {
		return c, errors.New("printer does not support job submission")
	}
	return c, nil
}

// Only the IPP attribute block is decoded. The attached document is streamed
// directly to the configured endpoint, with Content-Length preserved when known.
func exchange(ctx context.Context, uri string, m *ipp.Message, document io.Reader, size int64) (*ipp.Message, error) {
	header, err := m.EncodeBytes()
	if err != nil {
		return nil, err
	}
	var body io.Reader = bytes.NewReader(header)
	if document != nil && size != 0 {
		body = io.MultiReader(body, document)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+strings.TrimPrefix(uri, "ipp://"), body)
	if err != nil {
		return nil, err
	}
	if size >= 0 {
		req.ContentLength = int64(len(header)) + size
	}
	req.Header.Set("Content-Type", ipp.ContentType)
	req.Header.Set("Accept", ipp.ContentType)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("IPP connection: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(resp.Status)
	}
	var result ipp.Message
	err = result.DecodeEx(io.LimitReader(resp.Body, 1<<20), ipp.DecoderOptions{EnableWorkarounds: true})
	if err != nil || result.RequestID != m.RequestID {
		return nil, errors.New("invalid IPP response")
	}
	return &result, nil
}

func allowed(op ipp.Op) bool {
	switch op {
	case ipp.OpGetPrinterAttributes, ipp.OpValidateJob, ipp.OpPrintJob, ipp.OpCreateJob, ipp.OpSendDocument, ipp.OpCancelJob, ipp.OpGetJobAttributes, ipp.OpGetJobs:
		return true
	}
	return false
}

// Map job resources into this printer's namespace, not just the bridge host.
// This keeps two printers with the same /jobs/1 path independent.
func (p printer) upstream(m *ipp.Message) error {
	target, _ := url.Parse(p.URI)
	for _, g := range m.Groups {
		for i, a := range g.Attrs {
			switch a.Name {
			case "document-format":
				if p.Convert && a.Values[0].V.String() == "image/urf" {
					g.Attrs[i] = attr(a.Name, ipp.TagMimeType, "image/pwg-raster")
				}
			case "printer-uri", "job-printer-uri":
				g.Attrs[i] = attr(a.Name, ipp.TagURI, p.URI)
			case "job-uri":
				u, err := url.Parse(a.Values[0].V.String())
				if err != nil || !strings.HasPrefix(u.Path, p.path()+"/job/") {
					return errors.New("invalid job URI")
				}
				job := url.URL{Scheme: "ipp", Host: target.Host, Path: strings.TrimPrefix(u.Path, p.path()+"/job")}
				g.Attrs[i] = attr(a.Name, ipp.TagURI, job.String())
			}
		}
	}
	return nil
}

func (p printer) downstream(m *ipp.Message, public string) {
	for j := range m.Groups {
		g := &m.Groups[j]
		if p.Convert && g.Tag == ipp.TagPrinterGroup {
			g.Attrs = slices.DeleteFunc(g.Attrs, func(a ipp.Attribute) bool { return a.Name == "urf-supported" })
			urf := ipp.Attribute{Name: "urf-supported"}
			for _, v := range strings.Split(p.urf, ",") {
				urf.Values.Add(ipp.TagKeyword, ipp.String(v))
			}
			g.Attrs.Add(urf)
		}
		for i, a := range g.Attrs {
			switch a.Name {
			case "printer-uri-supported", "job-printer-uri", "printer-uri":
				g.Attrs[i] = attr(a.Name, ipp.TagURI, public)
			case "printer-uuid":
				g.Attrs[i] = attr(a.Name, ipp.TagURI, "urn:uuid:"+p.uuid())
			case "printer-name", "printer-dns-sd-name":
				g.Attrs[i] = attr(a.Name, ipp.TagName, p.Name)
			case "uri-security-supported", "uri-authentication-supported":
				g.Attrs[i] = attr(a.Name, ipp.TagKeyword, "none")
			case "job-uri":
				if u, err := url.Parse(a.Values[0].V.String()); err == nil {
					g.Attrs[i] = attr(a.Name, ipp.TagURI, public+"/job"+u.EscapedPath())
				}
			case "document-format-supported":
				if p.Convert {
					g.Attrs[i].Values.Add(ipp.TagMimeType, ipp.String("image/urf"))
				}
			case "compression-supported":
				if p.Convert {
					g.Attrs[i] = attr(a.Name, ipp.TagKeyword, "none")
				}
			case "operations-supported":
				var ops ipp.Values
				for _, v := range a.Values {
					if op, ok := v.V.(ipp.Integer); ok && allowed(ipp.Op(op)) {
						ops.Add(v.T, v.V)
					}
				}
				g.Attrs[i].Values = ops
			}
		}
	}
}

func writeIPP(w http.ResponseWriter, m *ipp.Message) {
	data, err := m.EncodeBytes()
	if err != nil {
		http.Error(w, "cannot encode response", 502)
		return
	}
	w.Header().Set("Content-Type", ipp.ContentType)
	_, _ = w.Write(data)
}

func (b *bridge) print(w http.ResponseWriter, r *http.Request) {
	if typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); typ != ipp.ContentType {
		http.Error(w, "expected application/ipp", 415)
		return
	}
	b.mu.Lock()
	var p printer
	if ptr := b.printers[r.PathValue("id")]; ptr != nil {
		p = *ptr
	}
	b.mu.Unlock()
	if !p.shared() {
		http.NotFound(w, r)
		return
	}
	select {
	case b.streams <- struct{}{}:
		defer func() { <-b.streams }()
	default:
		http.Error(w, "busy", 503)
		return
	}
	const maxHeader = 128 << 10
	header := &io.LimitedReader{R: r.Body, N: maxHeader}
	var m ipp.Message
	if err := m.Decode(header); err != nil || len(m.Operation) == 0 {
		http.Error(w, "invalid IPP request", 400)
		return
	}
	version := m.Version
	fail := func(status ipp.Status) {
		res := ipp.NewResponse(version, status, m.RequestID)
		language(res)
		writeIPP(w, res)
	}
	op := ipp.Op(m.Code)
	if !allowed(op) {
		fail(ipp.StatusErrorOperationNotSupported)
		return
	}
	convert := p.Convert && first(m.Operation, "document-format") == "image/urf"
	if compression := first(m.Operation, "compression"); convert && compression != "" && compression != "none" {
		fail(ipp.StatusErrorCompressionNotSupported)
		return
	}
	if err := p.upstream(&m); err != nil {
		fail(ipp.StatusErrorBadRequest)
		return
	}
	if m.Version > ipp.Version(p.version) {
		m.Version = ipp.Version(p.version)
	}
	size := r.ContentLength
	if size >= 0 {
		size -= maxHeader - header.N
	}
	job := op == ipp.OpPrintJob || op == ipp.OpSendDocument
	var document io.Reader = r.Body
	if convert && job {
		reader, err := newRasterReader(r.Body, p.raster)
		if err != nil {
			b.record(p, false, errRaster.Error())
			fail(ipp.StatusErrorDocumentFormatError)
			return
		}
		document, size = reader, -1
	}
	res, err := exchange(r.Context(), p.URI, &m, document, size)
	if err != nil {
		if errors.Is(err, errRaster) {
			b.record(p, false, errRaster.Error())
			fail(ipp.StatusErrorDocumentFormatError)
			return
		}
		if job {
			b.record(p, false, "Printer unreachable")
		}
		fail(ipp.StatusErrorServiceUnavailable)
		return
	}
	if job {
		if res.Code < 0x100 {
			b.record(p, true, "Accepted by printer")
		} else {
			b.record(p, false, ipp.Status(res.Code).String())
		}
	}
	res.Version = version
	p.downstream(res, "ipp://"+b.address()+p.path())
	writeIPP(w, res)
}
