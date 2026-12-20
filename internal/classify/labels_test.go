package classify

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"paperless/internal/config"
	"paperless/internal/document"
)

func labelDoc(contents ...string) document.Document {
	d := document.Document{}
	for i, content := range contents {
		d.Blocks = append(d.Blocks, document.Block{ID: i + 1, Page: 1, Content: content})
	}
	return d
}

func labelTypes(labels []BlockLabel) string {
	types := []string{}
	for _, label := range labels {
		types = append(types, label.Type)
	}
	return strings.Join(types, " ")
}

func TestOnlyOneTitleAndAddressee(t *testing.T) {
	d := labelDoc("Strom und Gas", "Erika Beispiel\nWaldweg 1", "Jahresabrechnung", "Sehr geehrte Frau Beispiel,")
	scores := []map[string]float64{
		{"subject": .53, "footer": .3},
		{"recipient": .78},
		{"subject": .87},
		{"recipient": .96, "text": .03},
	}
	if got := labelTypes(settleLabels(d, scores)); got != "footer recipient subject text" {
		t.Fatal(got)
	}
	// Extracted fields outrank the model's strongest claim.
	d.Unified = &document.Unified{Subject: "Strom und Gas", SubjectSourceIDs: []int{1}}
	scores[2]["reference"] = .1
	if got := labelTypes(settleLabels(d, scores)); got != "subject recipient reference text" {
		t.Fatal(got)
	}
}

func TestReceiptHasNoTitleOrAddressee(t *testing.T) {
	d := labelDoc("Buchladen", "Der Garten im Juni 14,99", "Ihr Team")
	d.Blocks[1].TableCandidate = true
	d.Unified = &document.Unified{Kind: KindReceipt, Subject: receiptSubject}
	labels := settleLabels(d, []map[string]float64{{"sender": .9}, {"subject": .5, "items": .4}, {"recipient": .6, "footer": .3}})
	if got := labelTypes(labels); got != "sender items footer" || labels[1].Representation != "table" {
		t.Fatal(got, labels)
	}
}

func TestSecondReading(t *testing.T) {
	for subject, want := range map[string]string{
		"":                           "Kassenbon",
		"Der Garten im Juni":         "Kassenbon",
		"Umtausch nur mit Kassenbon": "Kassenbon",
		"Kundenbeleg":                "Kundenbeleg",
		"RECHNUNG Nr. 59198":         "RECHNUNG Nr. 59198",
	} {
		u := &document.Unified{Subject: subject, Recipient: document.Party{Names: []string{"Frau Kasse"}}}
		applySecondReading(u, secondReading{Kind: KindReceipt}, false, nil)
		if u.Subject != want || len(u.Recipient.Names) != 0 {
			t.Errorf("%q became %q for %v", subject, u.Subject, u.Recipient.Names)
		}
	}
	saved := &document.Unified{Recipient: document.Party{Names: []string{"Alex Example"}}}
	applySecondReading(saved, secondReading{Kind: KindReceipt}, false, []config.RecipientProfile{{Name: "Alex Example"}})
	if len(saved.Recipient.Names) != 1 {
		t.Error("dropped a saved recipient")
	}
	letter := &document.Unified{Subject: "Erinnerung an die Abgabe"}
	applySecondReading(letter, secondReading{Kind: KindReceipt}, true, nil)
	if letter.Kind != "" || letter.Subject != "Erinnerung an die Abgabe" {
		t.Error("an addressed letter became a receipt")
	}
	for alternative, disputed := range map[string]bool{"": false, "Erinnerung": false, "Bescheid": true} {
		u := &document.Unified{Subject: "Erinnerung an die Abgabe", ExtractionStatus: "complete"}
		applySecondReading(u, secondReading{Kind: "letter", Subject: alternative}, true, nil)
		c := Classification{}
		ApplyUnified(&c, u)
		if c.MetadataNeedsReview != disputed || c.Subject != "Erinnerung an die Abgabe" {
			t.Errorf("%q: review %v, subject %q", alternative, c.MetadataNeedsReview, c.Subject)
		}
	}
}

func TestLabelBlocksAsksInBatchesPerPage(t *testing.T) {
	sizes := []int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			State     string                     `json:"state"`
			Questions map[string]json.RawMessage `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		sizes = append(sizes, len(request.Questions))
		answers := map[string]any{}
		for key := range request.Questions {
			answers[key] = map[string]any{"choice": "text", "probabilities": map[string]float64{"text": 1}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
	}))
	defer server.Close()
	cfg := config.Default()
	cfg.Labels.Endpoint = server.URL
	d := labelDoc(strings.Split(strings.Repeat("x ", 20), " ")[:20]...)
	for i := 18; i < 20; i++ {
		d.Blocks[i].Page = 2
	}
	labels, err := LabelBlocks(t.Context(), cfg, d)
	if err != nil || len(labels) != 20 || len(sizes) != 3 || sizes[0] != 16 || sizes[1] != 2 || sizes[2] != 2 {
		t.Fatal(sizes, labels, err)
	}
	cfg.Labels.Engine, cfg.LLM.Provider = config.LabelsBonsai, "ollama"
	if _, err := LabelBlocks(t.Context(), cfg, d); err != ErrNoLabels {
		t.Fatal(err)
	}
}

func TestFreeTextInClassificationIsBounded(t *testing.T) {
	var check func(name string, schema map[string]any)
	check = func(name string, schema map[string]any) {
		if schema["type"] == "string" && schema["enum"] == nil && schema["maxLength"] == nil {
			t.Errorf("%s can run until the output is cut off", name)
		}
		if items, ok := schema["items"].(map[string]any); ok {
			check(name+" items", items)
		}
		if properties, ok := schema["properties"].(map[string]any); ok {
			for key, value := range properties {
				check(key, value.(map[string]any))
			}
		}
	}
	check("classification", classificationJSONSchema([]string{"Personal"}))
}

func TestGuessedRecipientIsNotTheShop(t *testing.T) {
	shop := document.Party{Names: []string{"Buchladen Morgenrot"}}
	for _, tc := range []struct {
		name, recipient, want string
		profile               int64
		unified               document.Unified
	}{
		{"receipt", "some-guess", "", 0, document.Unified{Kind: KindReceipt, Sender: shop}},
		{"letter from the shop", "buchladen-morgenrot", "", 0, document.Unified{Sender: shop}},
		{"other guess", "alex-example", "alex-example", 0, document.Unified{Sender: shop}},
		{"saved recipient", "alex-example", "alex-example", 3, document.Unified{Kind: KindReceipt, Sender: shop}},
	} {
		c := Classification{Recipient: tc.recipient, RecipientProfileID: tc.profile}
		ApplyUnified(&c, &tc.unified)
		if c.Recipient != tc.want {
			t.Errorf("%s: recipient %q, want %q", tc.name, c.Recipient, tc.want)
		}
	}
}
