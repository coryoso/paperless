package classify

import (
	"slices"
	"strings"

	"paperless/internal/config"
	"paperless/internal/document"
)

// nameTokens compares names by their words, so "GbR Muster & Beispiel" and
// "Beispiel und Muster GbR" are the same party.
func nameTokens(name string) (words []string, joint bool) {
	// Keep "&" as a word. Slug drops it, and it separates two people.
	for _, word := range strings.Split(Slug(strings.ReplaceAll(name, "&", " und ")), "-") {
		switch word {
		case "und", "and", "u":
			joint = true
		case "", "gbr", "egbr", "gmbh", "ug", "ag", "kg", "ohg", "firma", "herr", "herrn", "frau", "dr", "prof":
		default:
			words = append(words, word)
		}
	}
	return words, joint
}

// addresseeProfile finds the one saved recipient whose full name is in the
// address window. Learned spellings are not used: the window is exact.
func addresseeProfile(name string, profiles []config.RecipientProfile) (config.RecipientProfile, bool) {
	words, joint := nameTokens(name)
	legal := businessScope(name)
	best, found, bestScore, tied := config.RecipientProfile{}, false, 0, false
	for _, profile := range profiles {
		own, ownJoint := nameTokens(profile.Name)
		if len(own) == 0 || slices.ContainsFunc(own, func(word string) bool { return !slices.Contains(words, word) }) {
			continue
		}
		business := profile.Scope == "gbr" || profile.Scope == "organization"
		if legal != "" && profile.Scope != legal || joint && !ownJoint && !business {
			continue // a partnership or two people are not one of them privately
		}
		if legal == "" && business && !joint && len(own) < len(words) {
			continue
		}
		score := 10 * len(own)
		if joint == ownJoint {
			score += 5
		}
		if score > bestScore {
			best, found, bestScore, tied = profile, true, score, false
		} else if score == bestScore {
			tied = true
		}
	}
	return best, found && !tied
}

// ApplyAddressee files a letter for the party printed in its address window. It
// runs after text-based classification, which can mistake a caseworker, the
// sender or a person in care of a company for the recipient.
func ApplyAddressee(c Classification, d document.Document, cfg config.Config, text string, folders []string, history []RoutingExample) Classification {
	facts := readLetter(d)
	name := windowRecipient(facts.Recipient)
	if name == "" || businessRecipientContext(text, Slug(name)) != "" {
		return c
	}
	profile, ok := addresseeProfile(name, cfg.RecipientProfiles)
	if !ok {
		return c
	}
	before := c
	c.Recipient, c.DetectedRecipient = Slug(profile.Name), Slug(name)
	c.RecipientProfileID, c.RecipientScope = profile.ID, profile.Scope
	c.RecipientType = "person"
	if profile.Scope == "gbr" || profile.Scope == "organization" {
		c.RecipientType = "company"
	}
	c.RecipientEvidence = strings.Join(facts.Recipient, "\n")
	c.RecipientAddress = strings.Join(facts.Address, "\n")
	// Business matters addressed to a person can belong to either capacity.
	c.RecipientNeedsReview = profile.Scope == "personal" && businessObligation(text)
	if before.Recipient != c.Recipient || before.RecipientScope != c.RecipientScope {
		applyLearnedRouting(&c, relevantExamples(c, history, folders, cfg))
	}
	validateRecipientFolder(&c, cfg)
	return c
}

// SameNameMisread reports whether a detected name is this recipient with OCR
// errors, another word order or extra words. Approvals correct wrong guesses too,
// and learning those would make a shop or an office an alias of the user.
func SameNameMisread(profile, detected string) bool {
	own, _ := nameTokens(profile)
	words, _ := nameTokens(detected)
	if len(own) == 0 {
		return false
	}
	for _, want := range own {
		if !slices.ContainsFunc(words, func(word string) bool { return editDistance(want, word) <= max(1, len(want)/4) }) {
			return false
		}
	}
	return true
}

func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		diagonal := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			diagonal, row[j] = row[j], min(row[j]+1, row[j-1]+1, diagonal+cost)
		}
	}
	return row[len(b)]
}
