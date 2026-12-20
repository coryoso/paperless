package classify

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"paperless/internal/config"
	"paperless/internal/decide"
	"paperless/internal/document"
)

// UnifyDocument consolidates the blocks and fills the filing fields. It reads the
// first page as a whole, so one wrongly labelled block cannot hide a field.
func UnifyDocument(ctx context.Context, cfg config.Config, d document.Document) (*document.Unified, error) {
	u := document.Consolidate(d.Blocks)
	defer func() { u.Normalized = document.NormalizeMetadata(u) }()
	if len(d.Blocks) == 0 {
		u.ExtractionStatus = "complete"
		return u, nil
	}
	facts := readLetter(d)
	fields, err := readLetterFields(ctx, cfg, d, facts)
	u.ExtractionStatus = "complete"
	if err != nil {
		// The letter's structure still identifies most parties without a model.
		fields = letterFields{Sender: facts.ReturnAddress, Date: likelyDate(facts.Dates).ISO}
		u.ExtractionStatus = "failed"
		if errors.Is(err, errNoExtractionModel) {
			u.ExtractionStatus, err = "unavailable", nil
		}
	}
	ground := func(role, value string) []int {
		if value = strings.TrimSpace(value); value == "" {
			return nil
		}
		return valueSources(d.Blocks, role, value)
	}
	add := func(party *document.Party, values *[]string, role, value string) {
		if ids := ground(role, value); len(ids) > 0 {
			*values = append(*values, strings.TrimSpace(value))
			party.SourceIDs = appendUnique(party.SourceIDs, ids...)
		}
	}
	recipient := windowRecipient(facts.Recipient)
	if recipient == "" {
		recipient = windowRecipient([]string{fields.Recipient})
		if recipient != "" && (containsName(recipient, fields.Sender) || !addressedTo(d, recipient, cfg)) {
			recipient = ""
		}
	}
	if len(facts.Recipient) > 0 {
		// The window was read from positioned lines, so it is on the page even
		// where a block mixes it with the column beside it.
		u.Recipient.Names = []string{recipient}
		u.Recipient.Addresses = []string{strings.Join(facts.Address, "\n")}
		for _, line := range slices.Concat(facts.Recipient, facts.Address) {
			u.Recipient.SourceIDs = appendUnique(u.Recipient.SourceIDs, valueSources(d.Blocks, "recipient", line)...)
		}
	} else {
		add(&u.Recipient, &u.Recipient.Names, "recipient", recipient)
	}
	// A letter is never from its own addressee, a common mistake of small models.
	if sender := strings.TrimSpace(fields.Sender); sender != "" && recipient != "" && compactName(sender) == compactName(recipient) {
		fields.Sender = facts.ReturnAddress
		if compactName(fields.Sender) == compactName(recipient) {
			fields.Sender = ""
		}
	}
	add(&u.Sender, &u.Sender.Names, "sender", fields.Sender)
	if len(u.Sender.Names) == 0 {
		add(&u.Sender, &u.Sender.Names, "sender", facts.ReturnAddress)
	}
	if len(u.Sender.Names) == 0 && u.ExtractionStatus == "complete" {
		u.ExtractionStatus = "partial"
	}
	if postal := strings.Join(facts.Address, " "); postal == "" || compactName(fields.SenderAddress) != compactName(postal) {
		add(&u.Sender, &u.Sender.Addresses, "sender", fields.SenderAddress)
	}
	add(&u.Sender, &u.Sender.Phones, "sender", fields.SenderPhone)
	if strings.Contains(fields.SenderEmail, "@") {
		add(&u.Sender, &u.Sender.Emails, "sender", fields.SenderEmail)
	}
	add(&u.Sender, &u.Sender.Websites, "sender", fields.SenderWebsite)
	if deliveryNote.MatchString(fields.Subject) {
		fields.Subject = ""
	}
	// The printed title also replaces a subject the model put in its own words.
	for _, subject := range []string{fields.Subject, likelyTitle(d)} {
		if ids := valueSources(d.Blocks, "subject", subject); len(ids) > 0 {
			u.Subject, u.SubjectSourceIDs = strings.TrimSpace(subject), ids
			break
		}
	}
	if decide.Available(cfg) == nil {
		// The fields stand without this check, so a failure only skips it.
		if reading, checkErr := readAgain(ctx, cfg, d); checkErr == nil {
			applySecondReading(u, reading, len(facts.Recipient) > 0, cfg.RecipientProfiles)
		}
	}
	for _, candidate := range facts.Dates {
		if candidate.ISO == fields.Date {
			u.Date, u.DateSourceIDs = candidate.ISO, []int{candidate.BlockID}
			break
		}
	}
	return u, err
}

// applySecondReading names receipts and compares the subject of everything else.
// Receipts rarely print a title, and any other line makes a misleading filename.
func applySecondReading(u *document.Unified, reading secondReading, addressed bool, profiles []config.RecipientProfile) {
	if reading.Kind == KindReceipt && !addressed {
		u.Kind = KindReceipt
		if !receiptTitle.MatchString(strings.Trim(u.Subject, " *-–=_")) {
			u.Subject, u.SubjectSourceIDs = receiptSubject, []int{}
		}
		// Names on a receipt are staff or the shop, unless it is a saved recipient.
		known := func(name string) bool {
			return slices.ContainsFunc(profiles, func(p config.RecipientProfile) bool { return profileMatchesName(p, name) })
		}
		if !slices.ContainsFunc(u.Recipient.Names, known) {
			u.Recipient = document.EmptyParty()
		}
		return
	}
	// The small model often misses a title, so only a different one counts.
	if reading.Subject != "" && !containsName(u.Subject, reading.Subject) {
		u.SubjectAlternative = reading.Subject
	}
}

func appendUnique(ids []int, extra ...int) []int {
	for _, id := range extra {
		found := false
		for _, v := range ids {
			found = found || v == id
		}
		if !found {
			ids = append(ids, id)
		}
	}
	return ids
}

// Locate evidence ourselves: a model's guessed block number is not provenance.
// Prefer a block with the matching label, but a wrong label is no reason to drop
// a value that is printed on the page.
func valueSources(blocks []document.Block, role, value string) []int {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	for _, labelled := range []bool{true, false} {
		for _, b := range blocks {
			if (!labelled || b.Type == role) && groundedValue(b.Content, value) {
				return []int{b.ID}
			}
		}
	}
	// Names and titles may span adjacent fragments on the same page.
	for _, labelled := range []bool{true, false} {
		for i, b := range blocks {
			if labelled && b.Type != role {
				continue
			}
			text := b.Content
			ids := []int{b.ID}
			for j := i + 1; j < len(blocks) && j <= i+3 && blocks[j].Page == b.Page; j++ {
				if labelled && blocks[j].Type != role {
					continue
				}
				text += "\n" + blocks[j].Content
				ids = append(ids, blocks[j].ID)
				if groundedValue(text, value) {
					return ids
				}
			}
		}
	}
	return nil
}
func containsName(a, b string) bool {
	a, b = compactName(a), compactName(b)
	return a != "" && b != "" && (strings.Contains(a, b) || strings.Contains(b, a))
}

func groundedValue(source, value string) bool {
	compact := func(s string) string { return strings.ReplaceAll(document.Normalize(s), " ", "") }
	v := compact(value)
	return v != "" && strings.Contains(compact(source), v)
}

// ApplyUnified updates presentation/filenames without bypassing recipient routing
// and identity checks performed by the filing classifier.
func ApplyUnified(c *Classification, u *document.Unified) {
	if u == nil {
		return
	}
	if validDate(u.Date) {
		c.DocumentDate = u.Date
	}
	c.Subject = u.Subject
	if u.Normalized == nil {
		u.Normalized = document.NormalizeMetadata(u)
	}
	c.Metadata = u.Normalized
	c.SenderDisplay = strings.Join(c.Metadata.Sender.Names, ", ")
	c.RecipientDisplay = strings.Join(c.Metadata.Recipient.Names, ", ")
	// Routing guesses a recipient even when none is printed, often the issuer.
	// Approving that guess would save a shop as a recipient.
	if c.RecipientProfileID == 0 && c.RecipientDisplay == "" && (u.Kind == KindReceipt || guessedSender(c, u)) {
		c.Recipient = ""
	}
	sender := c.Sender
	if c.SenderDisplay != "" {
		sender = u.Sender.Names[0]
	}
	subject := c.Subject
	if subject == "" {
		subject = "document"
	}
	c.SuggestedFilename = BuildFilename(c.DocumentDate, sender, subject)
	if u.SubjectAlternative != "" {
		c.MetadataNeedsReview = true
		c.Reasons = append(c.Reasons, fmt.Sprintf("Check the subject: it may be %q", clip(u.SubjectAlternative, 120)))
	}
	if u.ExtractionStatus != "complete" {
		c.MetadataNeedsReview = true
		c.Reasons = append(c.Reasons, fmt.Sprintf("Unified metadata extraction %s; check the source blocks", u.ExtractionStatus))
	}
}

func guessedSender(c *Classification, u *document.Unified) bool {
	recipient := Slug(c.Recipient)
	if recipient == Slug(c.Sender) {
		return true
	}
	return slices.ContainsFunc(u.Sender.Names, func(name string) bool { return Slug(name) == recipient })
}
