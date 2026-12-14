package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	ipp "github.com/OpenPrinting/goipp"
)

// Ask for these explicitly: many devices omit media-col-ready from "all".
var detailAttributes = []string{
	"media-col-ready", "media-ready", "media-default", "media-col-default", "media-supported", "media-type-supported", "printer-input-tray",
	"printer-supply", "printer-supply-description", "marker-names", "marker-colors", "marker-levels", "marker-types",
	"printer-resolution-supported", "printer-resolution-default", "pages-per-minute", "pages-per-minute-color",
	"printer-state-reasons", "printer-state-message", "printer-is-accepting-jobs", "queued-job-count",
}

type printerDetails struct {
	Ready             []paper  `json:"mediaReady,omitempty"`
	Default           string   `json:"mediaDefault,omitempty"`
	Supported         []string `json:"mediaSupported,omitempty"`
	MediaTypes        []string `json:"mediaTypes,omitempty"`
	Trays             []tray   `json:"trays,omitempty"`
	Supplies          []supply `json:"supplies,omitempty"`
	Resolutions       []string `json:"resolutions,omitempty"`
	DefaultResolution string   `json:"defaultResolution,omitempty"`
	PPM               int      `json:"ppm,omitempty"`
	ColorPPM          int      `json:"colorPpm,omitempty"`
	Reasons           []string `json:"reasons,omitempty"`
	Message           string   `json:"message,omitempty"`
	Accepting         *bool    `json:"accepting,omitempty"`
	Queued            *int     `json:"queued,omitempty"`
}

type paper struct {
	Size   string `json:"size"`
	Source string `json:"source,omitempty"`
	Type   string `json:"type,omitempty"`
}

type tray struct {
	Name     string `json:"name"`
	Level    *int   `json:"level,omitempty"`
	Capacity *int   `json:"capacity,omitempty"`
}

type supply struct {
	Name    string `json:"name"`
	Color   string `json:"color,omitempty"`
	Percent *int   `json:"percent,omitempty"`
	Waste   bool   `json:"waste,omitempty"` // level means fullness, not remaining ink
}

// IPP and the Printer MIB use negative sentinels for unknown quantities.
// A real zero (empty tray, empty cartridge, no jobs) must survive JSON encoding.
func quantity(s string) *int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return nil
	}
	return &n
}

func readDetails(a ipp.Attributes) *printerDetails {
	d := &printerDetails{
		Ready:             mediaCollections(a, "media-col-ready"),
		Default:           first(a, "media-default"),
		Supported:         values(a, "media-supported"),
		MediaTypes:        values(a, "media-type-supported"),
		Supplies:          readSupplies(a),
		Resolutions:       values(a, "printer-resolution-supported"),
		DefaultResolution: first(a, "printer-resolution-default"),
		Message:           first(a, "printer-state-message"),
		Queued:            quantity(first(a, "queued-job-count")),
	}
	if len(d.Ready) == 0 {
		for _, size := range values(a, "media-ready") {
			if size != "" && size != "unknown" && size != "none" {
				d.Ready = append(d.Ready, paper{Size: size})
			}
		}
	}
	if d.Default == "" {
		if media := mediaCollections(a, "media-col-default"); len(media) > 0 {
			d.Default = media[0].Size
		}
	}
	for _, raw := range values(a, "printer-input-tray") {
		f := fields(raw)
		if name := f["name"]; name != "" && name != "auto" {
			d.Trays = append(d.Trays, tray{Name: name, Level: quantity(f["level"]), Capacity: quantity(f["maxcapacity"])})
		}
	}
	for _, reason := range values(a, "printer-state-reasons") {
		if reason != "none" && reason != "" {
			d.Reasons = append(d.Reasons, reason)
		}
	}
	if v, err := strconv.ParseBool(first(a, "printer-is-accepting-jobs")); err == nil {
		d.Accepting = &v
	}
	if n := quantity(first(a, "pages-per-minute")); n != nil {
		d.PPM = *n
	}
	if n := quantity(first(a, "pages-per-minute-color")); n != nil {
		d.ColorPPM = *n
	}
	return d
}

func mediaCollections(a ipp.Attributes, key string) []paper {
	var media []paper
	for _, v := range lookup(a, key) {
		col, ok := v.V.(ipp.Collection)
		if !ok {
			continue
		}
		members := ipp.Attributes(col)
		size := first(members, "media-size-name")
		if size == "" {
			for _, nested := range lookup(members, "media-size") {
				dims, ok := nested.V.(ipp.Collection)
				if !ok {
					continue
				}
				x := quantity(first(ipp.Attributes(dims), "x-dimension"))
				y := quantity(first(ipp.Attributes(dims), "y-dimension"))
				if x != nil && y != nil && *x > 0 && *y > 0 {
					// IPP dimensions are hundredths of a millimetre.
					size = fmt.Sprintf("%g × %g mm", float64(*x)/100, float64(*y)/100)
					break
				}
			}
		}
		if size == "" {
			size = first(members, "media-key")
		}
		if size != "" {
			media = append(media, paper{Size: size, Source: first(members, "media-source"), Type: first(members, "media-type")})
		}
	}
	return media
}

// printer-supply and printer-input-tray are semicolon-separated octet strings.
func fields(raw string) map[string]string {
	out := map[string]string{}
	for pair := range strings.SplitSeq(strings.TrimRight(raw, "\x00"), ";") {
		if key, val, ok := strings.Cut(pair, "="); ok {
			out[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(val)
		}
	}
	return out
}

func percent(level, capacity, unit string) *int {
	n := quantity(level)
	if n == nil {
		return nil
	}
	if strings.EqualFold(unit, "percent") || unit == "%" {
		if *n <= 100 {
			return n
		}
		return nil
	}
	max := quantity(capacity)
	if max == nil || *max == 0 || *n > *max {
		return nil
	}
	pct := int(math.Round(100 * float64(*n) / float64(*max)))
	return &pct
}

func at(list []string, i int) string {
	if i < len(list) {
		return strings.TrimSpace(list[i])
	}
	return ""
}

func readSupplies(a ipp.Attributes) []supply {
	var result []supply
	descriptions := values(a, "printer-supply-description")
	for i, raw := range values(a, "printer-supply") {
		f := fields(raw)
		if len(f) == 0 {
			continue
		}
		color := strings.ToLower(f["colorantname"])
		if color == "unknown" || color == "none" {
			color = ""
		}
		name := at(descriptions, i)
		if name == "" {
			name = strings.TrimSpace(color + " " + f["type"])
		}
		if name == "" {
			name = fmt.Sprintf("Supply %d", i+1)
		}
		waste := strings.EqualFold(f["class"], "receptacleThatIsFilled") || strings.HasPrefix(strings.ToLower(f["type"]), "waste")
		result = append(result, supply{Name: name, Color: color, Percent: percent(f["level"], f["maxcapacity"], f["unit"]), Waste: waste})
	}
	// CUPS and some printers use parallel marker-* arrays instead. Don't mix
	// indices between the two representations: their orders may differ.
	for _, s := range result {
		if s.Percent != nil {
			return result
		}
	}
	names, colors := values(a, "marker-names"), values(a, "marker-colors")
	levels, types := values(a, "marker-levels"), values(a, "marker-types")
	if len(result) > 0 {
		// Use a complete marker set if the standard supplies have no readings.
		for _, level := range levels {
			if percent(level, "", "percent") != nil {
				result = nil
				descriptions = nil
				break
			}
		}
		if len(result) > 0 {
			return result
		}
	}
	for i := range max(len(names), len(levels), len(descriptions)) {
		name := at(names, i)
		if name == "" {
			name = at(descriptions, i)
		}
		if name == "" {
			name = fmt.Sprintf("Supply %d", i+1)
		}
		waste := strings.HasPrefix(strings.ToLower(at(types, i)), "waste")
		result = append(result, supply{Name: name, Color: strings.ToLower(at(colors, i)), Percent: percent(at(levels, i), "", "percent"), Waste: waste})
	}
	return result
}
