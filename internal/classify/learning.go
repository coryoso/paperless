package classify

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"paperless/internal/config"
)

type RoutingExample struct {
	Sender         string `json:"sender"`
	Recipient      string `json:"recipient"`
	RecipientScope string `json:"recipient_scope"`
	Folder         string `json:"folder"`
	Filename       string `json:"filename"`
	Approvals      int64  `json:"approvals"`
}

// Learned is what earlier approvals teach about a document. The model chooses
// from a short list, but a learned destination may be any folder in Folders.
type Learned struct {
	Folders []string
	History []RoutingExample
	Similar []RoutingExample // closest first, one per document
}

// When this many of the five closest documents share a folder, it is almost always
// right, even against the sender's usual folder. Weaker agreement still beats the
// model's guess, but lowers the confidence.
const similarAgreement = 4

// eligibleExamples keeps examples for the same recipient whose folder still fits.
func eligibleExamples(c Classification, examples []RoutingExample, folders []string, cfg config.Config) []RoutingExample {
	out := []RoutingExample{}
	if c.Recipient == "" || c.RecipientScope == "unknown" || c.RecipientScope == "" {
		return out
	}
	for _, example := range examples {
		if !sameRecipient(c.Recipient, example.Recipient, c.RecipientScope, cfg.RecipientProfiles) || c.RecipientScope != example.RecipientScope {
			continue
		}
		if !folderAllowed(example.Folder, folders) || !FolderFitsRecipient(example.Folder, c, cfg.RecipientProfiles) {
			continue
		}
		if len(c.DocumentDate) >= 4 && folderHasDifferentYear(example.Folder, c.DocumentDate[:4]) {
			continue
		}
		out = append(out, example)
	}
	return out
}

// promptExamples are the approvals worth showing to the model: similar documents,
// then the same sender. Unrelated recent approvals mislead it, so they only fill
// in when there is nothing better.
func promptExamples(c Classification, learned Learned, cfg config.Config) []RoutingExample {
	out := []RoutingExample{}
	for _, example := range eligibleExamples(c, learned.Similar, learned.Folders, cfg) {
		i := slices.IndexFunc(out, func(e RoutingExample) bool { return e.Sender == example.Sender && e.Folder == example.Folder })
		if i < 0 {
			out = append(out, example)
		} else {
			out[i].Approvals += example.Approvals
		}
	}
	similar := len(out) > 0
	other := []RoutingExample{}
	for _, example := range eligibleExamples(c, learned.History, learned.Folders, cfg) {
		if slices.ContainsFunc(out, func(e RoutingExample) bool { return e.Sender == example.Sender && e.Folder == example.Folder }) {
			continue
		}
		if compactName(example.Sender) == compactName(c.Sender) {
			out = append(out, example)
		} else if !similar {
			other = append(other, example)
		}
	}
	out = append(out, other...)
	return out[:min(12, len(out))]
}

func sameRecipient(a, b, scope string, profiles []config.RecipientProfile) bool {
	if compactName(a) == compactName(b) {
		return true
	}
	for _, p := range profiles {
		if p.Scope != scope {
			continue
		}
		matchA, matchB := false, false
		for _, alias := range append([]string{p.Name}, p.Aliases...) {
			matchA = matchA || compactName(a) == compactName(alias)
			matchB = matchB || compactName(b) == compactName(alias)
		}
		if matchA && matchB {
			return true
		}
	}
	return false
}

type folderVotes struct {
	folder string
	votes  int64
}

// countFolders orders folders by votes, keeping the given order for ties.
func countFolders(examples []RoutingExample) (out []folderVotes, total int64) {
	for _, example := range examples {
		i := slices.IndexFunc(out, func(v folderVotes) bool { return v.folder == example.Folder })
		if i < 0 {
			i = len(out)
			out = append(out, folderVotes{folder: example.Folder})
		}
		out[i].votes += example.Approvals
		total += example.Approvals
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].votes > out[j].votes })
	return out, total
}

// applyLearnedRouting lets clear evidence from approvals choose the folder and
// keeps the other candidates as alternatives for the reviewer.
func applyLearnedRouting(c *Classification, learned Learned, cfg config.Config) {
	similar, compared := countFolders(eligibleExamples(*c, learned.Similar, learned.Folders, cfg))
	sender, approvals := countFolders(slices.DeleteFunc(eligibleExamples(*c, learned.History, learned.Folders, cfg), func(e RoutingExample) bool {
		return compactName(e.Sender) != compactName(c.Sender)
	}))
	suggested := c.SuggestedFolder
	switch {
	case len(similar) > 0 && similar[0].votes >= similarAgreement:
		c.SuggestedFolder = similar[0].folder
		c.Reasons = append(c.Reasons, fmt.Sprintf("%d of %d similar approved documents are in this folder", similar[0].votes, compared))
	case len(sender) > 0 && 2*sender[0].votes > approvals:
		c.SuggestedFolder = sender[0].folder
		c.Reasons = append(c.Reasons, "learned from approvals for the same sender, recipient and capacity")
	case len(similar) > 0:
		c.SuggestedFolder = similar[0].folder
		c.Confidence = min(c.Confidence, float64(similar[0].votes)/float64(compared))
		c.Reasons = append(c.Reasons, "similar approved documents suggest this folder, but not clearly")
	case len(sender) > 1 && sender[0].votes == sender[1].votes:
		c.SuggestedFolder = ""
		c.Reasons = append(c.Reasons, "conflicting approved destinations for this recipient")
	}

	rankings := []FolderRanking{}
	add := func(r FolderRanking) {
		if r.Folder != "" && len(rankings) < 5 && !slices.ContainsFunc(rankings, func(have FolderRanking) bool { return have.Folder == r.Folder }) {
			rankings = append(rankings, r)
		}
	}
	candidates := []FolderRanking{}
	for _, v := range similar {
		candidates = append(candidates, FolderRanking{v.folder, float64(v.votes) / float64(compared), fmt.Sprintf("%d of %d similar documents are filed here", v.votes, compared)})
	}
	for _, v := range sender {
		candidates = append(candidates, FolderRanking{v.folder, float64(v.votes) / float64(approvals), fmt.Sprintf("%d of %d approved documents from this sender are filed here", v.votes, approvals)})
	}
	candidates = append(candidates, c.FolderRankings...)
	candidates = append(candidates, rankSingle(suggested, c.Confidence, "Suggested from the document text")...)
	// The chosen folder comes first, with the evidence for it.
	for _, r := range candidates {
		if r.Folder == c.SuggestedFolder {
			add(r)
		}
	}
	for _, r := range candidates {
		add(r)
	}
	c.FolderRankings = rankings
}

// Include relevant learned destinations before the application caps the folder
// prompt, so a folder with an unrelated name can still be suggested.
func LearnedFolders(cfg config.Config, text, sender string, learned Learned) []string {
	recipient, typ := inferRecipient(text, cfg)
	c := Classification{Recipient: recipient, RecipientType: typ, Sender: Slug(sender)}
	assessRecipient(&c, cfg, text)
	out := []string{}
	// Similar documents count even if the recipient is not recognized yet.
	for _, e := range learned.Similar {
		if folderAllowed(e.Folder, learned.Folders) && !slicesContains(out, e.Folder) {
			out = append(out, e.Folder)
		}
	}
	for _, e := range promptExamples(c, learned, cfg) {
		if !slicesContains(out, e.Folder) {
			out = append(out, e.Folder)
		}
	}
	for _, p := range cfg.RecipientProfiles {
		if p.Scope == c.RecipientScope && sameRecipient(c.Recipient, p.Name, c.RecipientScope, cfg.RecipientProfiles) {
			for _, folder := range learned.Folders {
				if p.FolderPrefix != "" && (folder == p.FolderPrefix || strings.HasPrefix(folder, p.FolderPrefix+"/")) && len(out) < 24 && !slicesContains(out, folder) {
					out = append(out, folder)
				}
			}
		}
	}
	return out
}

func slicesContains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
