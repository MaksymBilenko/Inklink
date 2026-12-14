package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	ipp "github.com/OpenPrinting/goipp"
)

func TestProbeDetails(t *testing.T) {
	// Exercise actual wire types: multi-valued collections, language-tagged
	// descriptions, binary octet strings and sentinels must survive decoding.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m ipp.Message
		if err := m.Decode(r.Body); err != nil {
			t.Error(err)
			return
		}
		requested := values(m.Operation, "requested-attributes")
		for _, key := range []string{"media-col-ready", "media-ready", "printer-input-tray", "printer-supply", "printer-supply-description", "marker-levels", "printer-state-reasons", "pages-per-minute", "printer-resolution-supported"} {
			if !slices.Contains(requested, key) {
				t.Error("not requested:", key)
			}
		}
		res := ipp.NewResponse(m.Version, ipp.StatusOk, m.RequestID)
		language(res)
		res.Printer = ipp.Attributes{
			attr("document-format-supported", ipp.TagMimeType, "application/pdf"),
			attr("media-default", ipp.TagKeyword, "na_letter_8.5x11in"),
			attr("media-ready", ipp.TagKeyword, "iso_a4_210x297mm"),
			ipp.MakeAttr("media-col-ready", ipp.TagBeginCollection,
				ipp.Collection{attr("media-size-name", ipp.TagKeyword, "iso_a4_210x297mm"), attr("media-source", ipp.TagKeyword, "main"), attr("media-type", ipp.TagKeyword, "stationery")},
				ipp.Collection{ipp.MakeAttr("media-size", ipp.TagBeginCollection, ipp.Collection{
					ipp.MakeAttr("x-dimension", ipp.TagInteger, ipp.Integer(10160)), ipp.MakeAttr("y-dimension", ipp.TagInteger, ipp.Integer(15240)),
				}), attr("media-source", ipp.TagKeyword, "photo")}),
			ipp.MakeAttr("printer-input-tray", ipp.TagString, ipp.Binary("maxcapacity=250;level=0;name=main;"), ipp.Binary("level=-2;name=photo;")),
			ipp.MakeAttr("printer-supply", ipp.TagString,
				ipp.Binary("index=1;class=supplyThatIsConsumed;type=ink;unit=percent;level=0;colorantname=black;"),
				ipp.Binary("index=2;class=receptacleThatIsFilled;type=wasteInk;unit=milliliters;maxcapacity=80;level=20;"),
				ipp.Binary("index=3;type=ink;unit=percent;level=-3;colorantname=cyan;")),
			ipp.MakeAttr("printer-supply-description", ipp.TagTextLang, ipp.TextWithLang{Lang: "en", Text: "Black Ink"}, ipp.TextWithLang{Lang: "en", Text: "Waste Tank"}),
			ipp.MakeAttr("printer-resolution-supported", ipp.TagResolution, ipp.Resolution{Xres: 600, Yres: 600, Units: ipp.UnitsDpi}),
			ipp.MakeAttr("pages-per-minute", ipp.TagInteger, ipp.Integer(22)),
			ipp.MakeAttr("queued-job-count", ipp.TagInteger, ipp.Integer(0)),
			ipp.MakeAttr("printer-is-accepting-jobs", ipp.TagBoolean, ipp.Boolean(false)),
			attr("printer-state-reasons", ipp.TagKeyword, "media-empty-warning"),
		}
		writeIPP(w, res)
	}))
	defer srv.Close()
	c, err := probe(t.Context(), "ipp"+strings.TrimPrefix(srv.URL, "http")+"/ipp/print")
	if err != nil {
		t.Fatal(err)
	}
	d := c.Details
	if len(d.Ready) != 2 || d.Ready[0] != (paper{Size: "iso_a4_210x297mm", Source: "main", Type: "stationery"}) || d.Ready[1].Size != "101.6 × 152.4 mm" || d.Default != "na_letter_8.5x11in" {
		t.Fatalf("paper: %+v", d)
	}
	if len(d.Trays) != 2 || *d.Trays[0].Level != 0 || *d.Trays[0].Capacity != 250 || d.Trays[1].Level != nil {
		t.Fatal(d.Trays)
	}
	if len(d.Supplies) != 3 || d.Supplies[0].Name != "Black Ink" || *d.Supplies[0].Percent != 0 || !d.Supplies[1].Waste || *d.Supplies[1].Percent != 25 || d.Supplies[2].Percent != nil {
		t.Fatal(d.Supplies)
	}
	if d.PPM != 22 || *d.Queued != 0 || *d.Accepting || d.Resolutions[0] != "600x600dpi" || d.Reasons[0] != "media-empty-warning" {
		t.Fatal(d)
	}
}

func TestMissingDetails(t *testing.T) {
	a := ipp.Attributes{
		attr("media-default", ipp.TagKeyword, "iso_a4_210x297mm"),
		attr("media-supported", ipp.TagKeyword, "iso_a4_210x297mm"),
		ipp.MakeAttr("media-col-ready", ipp.TagUnknown, ipp.Void{}),
		ipp.MakeAttr("printer-supply", ipp.TagNoValue, ipp.Void{}),
		attr("printer-state-reasons", ipp.TagKeyword, "none"),
	}
	d := readDetails(a)
	if len(d.Ready) != 0 || len(d.Reasons) != 0 || len(d.Supplies) != 0 || d.Accepting != nil || d.Queued != nil {
		t.Fatalf("guessed missing readings: %+v", d)
	}
	a.Add(attr("media-ready", ipp.TagKeyword, "iso_a5_148x210mm"))
	a.Add(ipp.MakeAttr("marker-names", ipp.TagName, ipp.String("Black toner"), ipp.String("Cyan toner"), ipp.String("Drum")))
	a.Add(ipp.MakeAttr("marker-levels", ipp.TagInteger, ipp.Integer(74), ipp.Integer(-1)))
	a.Add(attr("marker-colors", ipp.TagName, "#000000"))
	d = readDetails(a)
	if len(d.Ready) != 1 || d.Ready[0].Size != "iso_a5_148x210mm" || len(d.Supplies) != 3 || *d.Supplies[0].Percent != 74 || d.Supplies[0].Color != "#000000" || d.Supplies[1].Percent != nil || d.Supplies[2].Percent != nil {
		t.Fatal(d)
	}
	for _, level := range []string{"-1", "-2", "unknown", "101", ""} {
		if percent(level, "100", "percent") != nil {
			t.Error("reported invalid percentage:", level)
		}
	}
	if percent("37", "-2", "sheets") != nil {
		t.Error("inferred percentage with unknown capacity")
	}
}

func TestBasicProbeFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m ipp.Message
		if err := m.Decode(r.Body); err != nil {
			t.Error(err)
			return
		}
		res := ipp.NewResponse(m.Version, ipp.StatusOk, m.RequestID)
		language(res)
		if slices.Contains(values(m.Operation, "requested-attributes"), "printer-supply") {
			res.Code = ipp.Code(ipp.StatusErrorAttributesOrValues)
		} else {
			res.Printer.Add(attr("document-format-supported", ipp.TagMimeType, "image/urf"))
		}
		writeIPP(w, res)
	}))
	defer srv.Close()
	c, err := probe(t.Context(), "ipp"+strings.TrimPrefix(srv.URL, "http"))
	if err != nil || !c.compatible() {
		t.Fatal(c, err)
	}
}
