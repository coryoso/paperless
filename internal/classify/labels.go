package classify

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"paperless/internal/config"
	"paperless/internal/decide"
	"paperless/internal/document"
)

// ErrNoLabels means no model is set up that can label blocks.
var ErrNoLabels = errors.New("no model available for block labels")

// blockRoles are the labels a block can get. Their order is part of the prompt.
var blockRoles = []decide.Option{
	{Key: "sender", Description: "Name of the shop, company or authority that issued the document"},
	{Key: "address", Description: "Postal address, phone, email or website"},
	{Key: "recipient", Description: "Name or address of the person or company the document is sent to"},
	{Key: "subject", Description: "Title or subject line saying what the document is"},
	{Key: "reference", Description: "Date, receipt number, customer number or cashier"},
	{Key: "items", Description: "Products or services bought, or their prices"},
	{Key: "totals", Description: "Total, payment or tax amounts"},
	{Key: "text", Description: "Running text of a letter"},
	{Key: "footer", Description: "Thank-you, slogan, return policy, bank details or legal notes"},
}

var greeting = regexp.MustCompile(`(?i)^(?:sehr geehrte|liebe[rs]?\s|hallo\b|guten tag|dear\b)`)

const (
	stateRunes = 9000 // keeps a page and its questions within the model's batch
	blockRunes = 200
)

// ApplyLabels stores the roles and regroups the document's text by them.
func ApplyLabels(d *document.Document, labels []BlockLabel) {
	for i, label := range labels {
		d.Blocks[i].Type, d.Blocks[i].Representation = label.Type, label.Representation
	}
	if d.Unified != nil {
		d.Unified.Groups = document.Consolidate(d.Blocks).Groups
		d.Unified.Normalized = document.NormalizeMetadata(d.Unified)
	}
}

// LabelBlocks gives every block one role. It prefers the decision model, which
// compares all roles at once, and otherwise asks Bonsai about each block. Call it
// after UnifyDocument, whose fields settle which block is the subject.
func LabelBlocks(ctx context.Context, cfg config.Config, d document.Document) ([]BlockLabel, error) {
	if decide.Available(cfg) == nil {
		return decideLabels(ctx, cfg, d)
	}
	if cfg.LLM.Enabled && cfg.LLM.Provider == "bonsai" {
		return LabelOCRBlocks(ctx, cfg, d.Blocks)
	}
	return nil, ErrNoLabels
}

func decideLabels(ctx context.Context, cfg config.Config, d document.Document) ([]BlockLabel, error) {
	if err := ValidateOCRBlocks(d.Blocks); err != nil {
		return nil, err
	}
	scores := make([]map[string]float64, len(d.Blocks))
	for start := 0; start < len(d.Blocks); {
		end := start
		for end < len(d.Blocks) && end-start < decide.MaxQuestions && d.Blocks[end].Page == d.Blocks[start].Page {
			end++
		}
		questions := []decide.Question{}
		for _, block := range d.Blocks[start:end] {
			questions = append(questions, decide.Question{
				Instructions: "What is this part of the document? Part: '" + strings.ReplaceAll(clip(block.Content, blockRunes), "\n", `\n`) + "'",
				Options:      blockRoles,
			})
		}
		answers, err := decide.Ask(ctx, cfg, pageText(d, d.Blocks[start].Page), questions)
		if err != nil {
			return nil, err
		}
		for i, answer := range answers {
			scores[start+i] = answer.Probabilities
		}
		start = end
	}
	return settleLabels(d, scores), nil
}

func pageText(d document.Document, page int) string {
	parts := []string{}
	for _, block := range d.Blocks {
		if block.Page == page {
			parts = append(parts, block.Content)
		}
	}
	return clip(strings.Join(parts, "\n\n"), stateRunes)
}

func clip(text string, limit int) string {
	runes := []rune(text)
	return string(runes[:min(len(runes), limit)])
}

// settleLabels turns scores into labels that make sense together: a document has
// one title and one addressee, so weaker claims fall back to their next-best role.
func settleLabels(d document.Document, scores []map[string]float64) []BlockLabel {
	barred := make([]map[string]bool, len(scores))
	roles := make([]string, len(scores))
	best := func(i int) string {
		role, top := "text", -1.0
		for _, option := range blockRoles {
			if p := scores[i][option.Key]; !barred[i][option.Key] && p > top {
				role, top = option.Key, p
			}
		}
		return role
	}
	for i, block := range d.Blocks {
		barred[i] = map[string]bool{}
		if greeting.MatchString(strings.TrimSpace(block.Content)) {
			barred[i]["recipient"], barred[i]["subject"], barred[i]["sender"] = true, true, true
		}
		roles[i] = best(i)
	}
	keep := func(role string, winners []int) {
		for i := range roles {
			if slices.Contains(winners, i) {
				roles[i] = role
			} else if barred[i][role] = true; roles[i] == role {
				roles[i] = best(i)
			}
		}
	}
	strongest := func(role string) []int {
		winner := -1
		for i := range roles {
			if roles[i] == role && (winner < 0 || scores[i][role] > scores[winner][role]) {
				winner = i
			}
		}
		if winner < 0 {
			return nil
		}
		return []int{winner}
	}
	printed := func(ids []int) []int {
		found := []int{}
		for i, block := range d.Blocks {
			if slices.Contains(ids, block.ID) {
				found = append(found, i)
			}
		}
		return found
	}
	// The extracted fields were checked against the page, so they decide which
	// block holds the addressee and the title. Only without them does the
	// strongest claim win. Receipts have no addressee.
	fields := d.Unified
	if fields == nil {
		fields = &document.Unified{}
	}
	addressees := []int{}
	if names, _, _ := addressWindow(d.Lines); len(names) > 0 {
		for i, block := range d.Blocks {
			if block.Page == 1 && (block.Position == nil || block.Position.Y < d.Lines[0].PageHeight*0.45) && holdsAddressee(block.Content, names) {
				addressees = append(addressees, i)
			}
		}
	}
	if len(addressees) == 0 && len(fields.Recipient.Names) > 0 {
		addressees = printed(valueSources(d.Blocks, "recipient", fields.Recipient.Names[0]))
	}
	if len(addressees) == 0 && fields.Kind != KindReceipt {
		addressees = strongest("recipient")
	}
	keep("recipient", addressees)
	titles := printed(fields.SubjectSourceIDs)
	if len(titles) == 0 && fields.Subject == "" {
		titles = strongest("subject")
	}
	keep("subject", titles)
	labels := make([]BlockLabel, len(roles))
	for i, block := range d.Blocks {
		representation := "paragraph"
		if block.TableCandidate && (roles[i] == "items" || roles[i] == "totals") {
			representation = "table"
		}
		labels[i] = BlockLabel{ID: block.ID, Type: roles[i], Representation: representation}
	}
	return labels
}

// holdsAddressee also accepts a block that continues into the next column.
func holdsAddressee(content string, names []string) bool {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		for _, name := range names {
			if line == name || len([]rune(name)) > 5 && strings.HasPrefix(line, name+" ") {
				return true
			}
		}
	}
	return false
}

const (
	KindReceipt = "receipt"
	noSubject   = "none"
	// receiptSubject names receipts that print no title of their own.
	receiptSubject = "Kassenbon"
)

// A receipt's own title starts with its type, as in "Kundenbeleg" or "Rechnung
// Nr. 12". "Umtausch nur mit Kassenbon" only mentions one.
var receiptTitle = regexp.MustCompile(`(?i)^(?:(?:kopie|ihre?|steuer)\s+)?\p{L}*(?:rechnung|quittung|beleg|bon|barverkauf|gutschrift|invoice|receipt)(?:\s+(?:nr|no)\b.{0,30})?$`)

// secondReading is the decision model's own view of the first page. It picks
// printed lines, independently of the model that extracted the fields.
type secondReading struct {
	Kind    string
	Subject string
}

func readAgain(ctx context.Context, cfg config.Config, d document.Document) (secondReading, error) {
	var state strings.Builder
	lines, options := []string{}, []decide.Option{}
	for _, block := range d.Blocks {
		if block.Page > 1 {
			break
		}
		place, _ := blockPlace(block, d.Lines)
		state.WriteString("[" + place + "]\n" + clip(block.Content, 500) + "\n\n")
		for _, line := range strings.Split(block.Content, "\n") {
			line = strings.TrimSpace(line)
			if letterCount(line) < 3 || slices.Contains(lines, line) || len(lines) >= 110 {
				continue
			}
			options = append(options, decide.Option{Key: "l" + strconv.Itoa(len(lines)), Description: place + ": " + clip(line, 110)})
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return secondReading{}, nil
	}
	answers, err := decide.Ask(ctx, cfg, clip(state.String(), stateRunes), []decide.Question{
		{Instructions: "Which line is the title or subject line that says what this document is, such as an invoice, reminder, notice or contract? Not a product, slogan, reference number, address, greeting or return policy.",
			Options: append(options, decide.Option{Key: noSubject, Description: "The page has no title or subject line"})},
		{Instructions: "What kind of document is this?", Options: []decide.Option{
			{Key: "letter", Description: "A letter, notice, invoice or form sent to someone"},
			{Key: KindReceipt, Description: "A till or card receipt from a shop, restaurant or service"},
			{Key: "other", Description: "Something else"},
		}},
	})
	if err != nil {
		return secondReading{}, err
	}
	reading := secondReading{Kind: answers[1].Choice}
	for i, line := range lines {
		if answers[0].Choice == "l"+strconv.Itoa(i) {
			reading.Subject = line
		}
	}
	return reading, nil
}

func letterCount(text string) int {
	n := 0
	for _, r := range text {
		if unicode.IsLetter(r) {
			n++
		}
	}
	return n
}
