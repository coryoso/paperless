package classify

import (
	"slices"
	"testing"

	"paperless/internal/config"
)

func TestLearnedRoutingPrefersAgreeingSimilarDocuments(t *testing.T) {
	const fines, tax, insurance = "Mobility/Fines", "Home/Property tax", "Insurance"
	example := func(sender, folder string, approvals int64) RoutingExample {
		return RoutingExample{Sender: sender, Recipient: "alex-example", RecipientScope: "personal", Folder: folder, Approvals: approvals}
	}
	similar := func(folders ...string) (out []RoutingExample) {
		for _, folder := range folders {
			out = append(out, example("police", folder, 1))
		}
		return out
	}
	for _, tt := range []struct {
		name             string
		similar, history []RoutingExample
		want, second     string
		confidence       float64
	}{
		{"agreement beats the model", similar(fines, fines, insurance, fines, fines), nil, fines, insurance, .98},
		{"agreement beats the sender", similar(fines, fines, fines, fines), []RoutingExample{example("town", insurance, 9)}, fines, insurance, .98},
		{"sender majority beats weak similarity", similar(insurance, fines), []RoutingExample{example("town", fines, 2), example("town", tax, 1)}, fines, insurance, .98},
		{"weak similarity beats the model", similar(insurance, fines, fines), nil, fines, insurance, 2. / 3},
		{"split sender leaves the model's folder", nil, []RoutingExample{example("town", fines, 2), example("town", insurance, 1), example("town", "Other", 1)}, tax, fines, .98},
		{"other senders are ignored", nil, []RoutingExample{example("shop", fines, 9)}, tax, "", .98},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := Classification{Sender: "town", Recipient: "alex-example", RecipientScope: "personal", SuggestedFolder: tax, Confidence: .98, FolderRankings: rankSingle(tax, .98, "model")}
			applyLearnedRouting(&c, Learned{Folders: []string{fines, tax, insurance, "Other"}, Similar: tt.similar, History: tt.history}, config.Default())
			second := ""
			if len(c.FolderRankings) > 1 {
				second = c.FolderRankings[1].Folder
			}
			if c.SuggestedFolder != tt.want || c.FolderRankings[0].Folder != tt.want || second != tt.second || c.Confidence != tt.confidence {
				t.Fatalf("got %+v", c)
			}
		})
	}

	// Documents for someone else must never choose the folder.
	c := Classification{Sender: "town", Recipient: "someone-else", RecipientScope: "personal", SuggestedFolder: tax}
	applyLearnedRouting(&c, Learned{Folders: []string{fines, tax}, Similar: similar(fines, fines, fines, fines)}, config.Default())
	if c.SuggestedFolder != tax {
		t.Fatalf("used another recipient's folder: %+v", c)
	}
}

func TestPromptExamplesLeaveOutUnrelatedRecentApprovals(t *testing.T) {
	c := Classification{Sender: "town", Recipient: "alex-example", RecipientScope: "personal"}
	recent := RoutingExample{Sender: "other-town", Recipient: "alex-example", RecipientScope: "personal", Folder: "Tax", Approvals: 1}
	similar := RoutingExample{Sender: "police", Recipient: "alex-example", RecipientScope: "personal", Folder: "Fines", Approvals: 1}
	learned := Learned{Folders: []string{"Tax", "Fines"}, History: []RoutingExample{recent, similar}, Similar: []RoutingExample{similar, similar}}
	got := promptExamples(c, learned, config.Default())
	if len(got) != 1 || got[0].Folder != "Fines" || got[0].Approvals != 2 {
		t.Fatalf("examples=%+v", got)
	}
	learned.Similar = nil
	if got = promptExamples(c, learned, config.Default()); !slices.ContainsFunc(got, func(e RoutingExample) bool { return e.Folder == "Tax" }) {
		t.Fatalf("without similar documents, recent approvals still help: %+v", got)
	}
}
