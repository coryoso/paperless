package classify

import (
	"slices"
	"testing"

	"paperless/internal/config"
	"paperless/internal/document"
)

func line(x, y float64, text string) document.Line {
	return document.Line{Page: 1, X: x, Y: y, H: 0.013, PageWidth: 2480, PageHeight: 3508, Text: text}
}

func TestAddressWindowIgnoresNeighbouringColumn(t *testing.T) {
	lines := []document.Line{
		line(0.11, 0.04, "Gemeinde Lindenau"),
		line(0.116, 0.152, "Gemeinde Lindenau ● Schulstraße 1 ● 12345 Lindenau"),
		line(0.116, 0.181, "GbR"), line(0.57, 0.181, "Zimmer 18"),
		line(0.115, 0.195, "Muster & Beispiel z.Hd. Erika Muster"), line(0.57, 0.196, "Sachbearbeiter Frau Huhn"),
		line(0.116, 0.213, "Waldweg 32"), line(0.57, 0.213, "Telefon 01234/753-521"),
		line(0.114, 0.227, "12345 Lindenau"),
	}
	names, address, sender := addressWindow(lines)
	if got := windowRecipient(names); got != "GbR Muster & Beispiel" {
		t.Fatalf("recipient %q from %q", got, names)
	}
	if !slices.Equal(address, []string{"Waldweg 32", "12345 Lindenau"}) || sender != "Gemeinde Lindenau" {
		t.Fatal(address, sender)
	}
}

func TestAddressWindowDropsDeliveryNotesAndReceipts(t *testing.T) {
	lines := []document.Line{
		line(0.11, 0.18, "Gegen Postzustellungsauftrag"), line(0.11, 0.195, "HERR"), line(0.11, 0.21, "ALEX BEISPIEL"),
		line(0.11, 0.225, "Waldweg 32"), line(0.11, 0.24, "12345 Lindenau"),
	}
	names, _, _ := addressWindow(lines)
	if got := windowRecipient(names); got != "ALEX BEISPIEL" {
		t.Fatal(got, names)
	}
	// A narrow till receipt starts with the shop's address, not a recipient.
	for i := range lines {
		lines[i].PageHeight = 7000
	}
	if names, _, _ := addressWindow(lines); len(names) != 0 {
		t.Fatal(names)
	}
}

func TestDatesIn(t *testing.T) {
	for text, want := range map[string][]string{
		"Datum: 30. April 2025":           {"2025-04-30"},
		"Vom 02.03.2026 bis 15. 02. 2026": {"2026-03-02", "2026-02-15"},
		"2026-01-09 14:37":                {"2026-01-09"},
		"11.09.25":                        {"2025-09-11"},
		"31.02.2026 Tel. 033762/753-521":  {},
		"Az. 12.345.6789":                 {},
	} {
		if got := datesIn(text); !slices.Equal(got, want) {
			t.Errorf("%q: got %v, want %v", text, got, want)
		}
	}
}

func TestLikelyTitle(t *testing.T) {
	d := document.Document{Blocks: []document.Block{{Page: 1, Content: "Beleg-Nr.: 12\nUm künftige Mahnungen zu vermeiden, zahlen Sie bitte."}, {Page: 1, Content: "** Letzte Mahnung **"}}}
	if got := likelyTitle(d); got != "Letzte Mahnung" {
		t.Fatal(got)
	}
}

func TestStructureFillsFieldsWithoutModel(t *testing.T) {
	cfg := config.Default()
	cfg.LLM.Enabled = false
	d := document.Document{
		Blocks: []document.Block{
			{ID: 1, Page: 1, Content: "Stadtwerke Lindenau GmbH, Schulstraße 1, 12345 Lindenau\nFrau\nErika Muster Zimmer 18\nWaldweg 32\n12345 Lindenau"},
			{ID: 2, Page: 1, Content: "Geboren am 01.01.1980"}, {ID: 3, Page: 1, Content: "Datum 03.02.2026"}, {ID: 4, Page: 1, Content: "Zahlungserinnerung"},
		},
		Lines: []document.Line{
			line(0.11, 0.165, "Stadtwerke Lindenau GmbH, Schulstraße 1, 12345 Lindenau"), line(0.11, 0.18, "Frau"), line(0.11, 0.195, "Erika Muster"),
			line(0.11, 0.21, "Waldweg 32"), line(0.11, 0.225, "12345 Lindenau"),
		},
	}
	u, err := UnifyDocument(t.Context(), cfg, d)
	if err != nil || u.ExtractionStatus != "unavailable" {
		t.Fatal(u.ExtractionStatus, err)
	}
	if !slices.Equal(u.Recipient.Names, []string{"Erika Muster"}) || !slices.Equal(u.Sender.Names, []string{"Stadtwerke Lindenau GmbH"}) || u.Date != "2026-02-03" || u.Subject != "Zahlungserinnerung" {
		t.Fatalf("%+v", u)
	}
	if !slices.Contains(u.Recipient.SourceIDs, 1) {
		t.Fatal("recipient has no source block", u.Recipient.SourceIDs)
	}
}

func TestAddresseeProfile(t *testing.T) {
	person := config.RecipientProfile{ID: 1, Name: "Erika Muster", Scope: "personal", Aliases: []string{"hauptsitz"}}
	gbr := config.RecipientProfile{ID: 2, Name: "Muster und Beispiel GbR", Scope: "gbr", Aliases: []string{"erika-muster"}}
	for name, want := range map[string]int64{
		"ERIKA MUSTER":                      1,
		"Muster, Erika":                     1,
		"GbR Muster & Beispiel":             2,
		"Erika Muster & Max Beispiel GbR":   2,
		"Muster, Erika und Beispiel, Max":   2,
		"Max Beispiel":                      0,
		"Erika Muster GmbH":                 0,
		"Erika Muster und Alex Unterschied": 0,
		"Hauptsitz":                         0,
	} {
		got, ok := addresseeProfile(name, []config.RecipientProfile{person, gbr})
		if got.ID != want || ok != (want != 0) {
			t.Errorf("%q: got %d %v, want %d", name, got.ID, ok, want)
		}
	}
}

func TestApplyAddresseeKeepsUncertainBusinessMattersInReview(t *testing.T) {
	cfg := config.Default()
	cfg.RecipientProfiles = []config.RecipientProfile{{ID: 1, Name: "Erika Muster", Scope: "personal"}}
	d := document.Document{Lines: []document.Line{line(0.11, 0.19, "Erika Muster"), line(0.11, 0.21, "Waldweg 32"), line(0.11, 0.225, "12345 Lindenau")}}
	wrong := Classification{Recipient: "stadtkasse", RecipientScope: "unknown", RecipientNeedsReview: true}
	if c := ApplyAddressee(wrong, d, cfg, "Ihre Stromrechnung", Learned{}); c.RecipientProfileID != 1 || c.RecipientScope != "personal" || c.RecipientNeedsReview || c.DetectedRecipient != "erika-muster" {
		t.Fatalf("%+v", c)
	}
	if c := ApplyAddressee(wrong, d, cfg, "Gewerbesteuer 2026", Learned{}); !c.RecipientNeedsReview {
		t.Fatal("business matter addressed to a person was not flagged")
	}
}

func TestSameNameMisread(t *testing.T) {
	for _, tc := range []struct {
		profile, detected string
		want              bool
	}{
		{"Cornelia Muster", "corneila-muster", true},
		{"Cornelia Muster", "muster-cornelia", true},
		{"Cornelia Muster", "cornelia-muster-waldweg", true},
		{"Cornelia Muster", "hauptsitz", false},
		{"Cornelia Muster", "muster", false},
		{"Muster und Beispiel GbR", "muster-beispiel-gbr", true},
		{"Muster und Beispiel GbR", "cornelia-muster", false},
	} {
		if got := SameNameMisread(tc.profile, tc.detected); got != tc.want {
			t.Errorf("%q, %q: got %v", tc.profile, tc.detected, got)
		}
	}
}
