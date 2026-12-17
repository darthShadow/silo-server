package dialoguelab

import (
	"html"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// QuoteLine is one line of an exchange: who says it (empty when the page
// names nobody) and what they say.
type QuoteLine struct {
	Speaker, Text string
}

// Exchange is one quote of a Wikiquote page: a run of lines, and the episode
// the page ties it to. Season 0 means the page does not narrow it down; Episode
// 0 with a season means the whole season.
type Exchange struct {
	Season, Episode int
	Lines           []QuoteLine
}

// maxExchangeChars drops an exchange longer than this: it is a scene, not a
// quote.
const maxExchangeChars = 1200

// skippedSections are the Wikiquote sections that hold no quotes.
var skippedSections = map[string]bool{
	"cast": true, "about": true, "quotes about": true, "taglines": true,
	"see also": true, "external links": true, "references": true,
}

var (
	headingRe    = regexp.MustCompile(`^(={2,6})\s*(.*?)\s*={2,6}\s*$`)
	episodeCode  = regexp.MustCompile(`\[(\d+)\.(\d+)\]`)
	seasonName   = regexp.MustCompile(`(?i)\b(?:season|series)\s+(\d+)\b`)
	rulerRe      = regexp.MustCompile(`(?i)^(?:-{4,}|\{\{\s*line\s*\}\}|<hr\s*/?>)$`)
	boldSpeaker  = regexp.MustCompile(`^'''\s*(.+?)\s*:?\s*'''\s*:?\s*(.*)$`)
	plainSpeaker = regexp.MustCompile(`^([A-Z][A-Za-z.' -]{0,30}):\s+(\S.*)$`)
	leadingNote  = regexp.MustCompile(`(?i)^\(\s*interview\s*\)\s*:?\s*`)

	refOrComment = regexp.MustCompile(`(?s)<ref[^>]*?/>|<ref[^>]*>.*?</ref>|<!--.*?-->`)
	lineBreak    = regexp.MustCompile(`(?i)<br\s*/?>`)
	htmlTag      = regexp.MustCompile(`<[^>]*>`)
	template     = regexp.MustCompile(`\{\{[^{}]*\}\}`)
	wikiLink     = regexp.MustCompile(`\[\[(?:[^\]|]*\|)?([^\]]*)\]\]`)
	externalLink = regexp.MustCompile(`\[https?://[^\s\]]+(?:\s+([^\]]*))?\]`)
	direction    = regexp.MustCompile(`''\s*\[[^\]]*\]\s*''|\[[^\]]*\]|''\s*\([^)]*\)\s*''`)
	emphasis     = regexp.MustCompile(`'{2,5}`)

	pageLink = regexp.MustCompile(`\[\[([^\]|#]+)(?:\|([^\]]*))?\]\]`)
)

// cleanText turns one line of wikitext into plain text: links reduced to their
// label, templates, references, stage directions and emphasis removed.
func cleanText(s string) string {
	s = refOrComment.ReplaceAllString(s, "")
	s = lineBreak.ReplaceAllString(s, " ")
	s = htmlTag.ReplaceAllString(s, "")
	for {
		next := template.ReplaceAllString(s, "")
		if next == s {
			break
		}
		s = next
	}
	s = wikiLink.ReplaceAllString(s, "$1")
	s = externalLink.ReplaceAllString(s, "$1")
	s = direction.ReplaceAllString(s, "")
	s = emphasis.ReplaceAllString(s, "")
	return strings.Join(strings.Fields(html.UnescapeString(s)), " ")
}

// isNavigation reports whether the text of a line is the page's season
// navigation ("1 2 3 ... 24 | Main" once its links are reduced to their
// labels): a run of at least three numbers with fewer than four words that
// hold a letter. A quote is words, so it never reads this way.
func isNavigation(text string) bool {
	numbers, words := 0, 0
	for _, token := range strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || r == '|' }) {
		switch {
		case strings.Trim(token, "0123456789") == "":
			numbers++
		case strings.ContainsFunc(token, unicode.IsLetter):
			words++
		}
	}
	return numbers >= 3 && words < 4
}

// quoteLine reads a ":" or "*" line: an optional bold speaker label, then the
// words. A line that is only bold text is the quote itself. A line of season
// navigation is no quote.
func quoteLine(line string) (QuoteLine, bool) {
	s := strings.TrimLeft(line, ":*#; \t")
	var speaker, text string
	if m := boldSpeaker.FindStringSubmatch(s); m != nil {
		speaker, text = cleanText(m[1]), cleanText(m[2])
		if text == "" {
			speaker, text = "", speaker
		}
	} else {
		text = cleanText(s)
		if m := plainSpeaker.FindStringSubmatch(text); m != nil {
			speaker, text = m[1], m[2]
		}
	}
	text = leadingNote.ReplaceAllString(text, "")
	if text == "" || isNavigation(text) {
		return QuoteLine{}, false
	}
	return QuoteLine{Speaker: speaker, Text: text}, true
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// scope is what the headings above a line say about it.
type scope struct {
	level           int
	season, episode int
	skip            bool
}

// ParseWikiquote reads the exchanges of a Wikiquote page. A heading with a
// code like [1.02] ties what follows to that episode; a heading naming a season
// ties it to the season; with neither, pageSeason (the season a season page
// covers, or 0) applies. The scope never widens inside a section.
//
// An exchange is the ":" lines between two boundaries (a heading, a ruler
// like "----", "{{line}}" or "<hr>", or a "*" line). A "*" line starts an
// exchange of its own; "**" lines (attributions) are skipped. Speaker labels,
// stage directions, links, templates and emphasis are stripped. Sections that
// hold no quotes (Cast, About and the like) are skipped, and an exchange over
// 1,200 characters is dropped.
func ParseWikiquote(wikitext string, pageSeason int) []Exchange {
	var (
		out   []Exchange
		lines []QuoteLine
		stack []scope
	)
	current := func() scope {
		if len(stack) == 0 {
			return scope{season: pageSeason}
		}
		return stack[len(stack)-1]
	}
	flush := func() {
		sc := current()
		chars := 0
		for _, l := range lines {
			chars += utf8.RuneCountInString(l.Speaker) + utf8.RuneCountInString(l.Text)
		}
		if !sc.skip && len(lines) > 0 && chars <= maxExchangeChars {
			out = append(out, Exchange{Season: sc.season, Episode: sc.episode, Lines: lines})
		}
		lines = nil
	}

	for _, raw := range strings.Split(wikitext, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case line == "":
		case rulerRe.MatchString(line):
			flush()
		case headingRe.MatchString(line):
			flush()
			m := headingRe.FindStringSubmatch(line)
			level, name := len(m[1]), m[2]
			for len(stack) > 0 && stack[len(stack)-1].level >= level {
				stack = stack[:len(stack)-1]
			}
			sc := current()
			sc.level = level
			if code := episodeCode.FindStringSubmatch(name); code != nil {
				sc.season, sc.episode = atoi(code[1]), atoi(code[2])
			} else if s := seasonName.FindStringSubmatch(cleanText(name)); s != nil {
				sc.season, sc.episode = atoi(s[1]), 0
			}
			if skippedSections[strings.ToLower(cleanText(name))] {
				sc.skip = true
			}
			stack = append(stack, sc)
		case strings.HasPrefix(line, "**"):
			// An attribution or a source note.
		case line[0] == '*':
			flush()
			if l, ok := quoteLine(line); ok {
				lines = append(lines, l)
			}
		case line[0] == ':':
			if l, ok := quoteLine(line); ok {
				lines = append(lines, l)
			}
		}
	}
	flush()
	return out
}

// SeasonLink is a link from a title's main Wikiquote page to the page of one
// season.
type SeasonLink struct {
	Season int
	Title  string
}

func seasonNumber(s string) int {
	if m := seasonName.FindStringSubmatch(s); m != nil {
		return atoi(m[1])
	}
	if s = strings.TrimSpace(s); s != "" && strings.Trim(s, "0123456789") == "" {
		return atoi(s)
	}
	return 0
}

// SeasonLinks lists the season pages a main page links from its "Seasons" or
// "Series" section, one per season, lowest first. A main page that holds the
// quotes itself has none.
func SeasonLinks(wikitext string) []SeasonLink {
	var (
		out       []SeasonLink
		inSection bool
		level     int
		seen      = map[int]bool{}
	)
	for _, raw := range strings.Split(wikitext, "\n") {
		line := strings.TrimSpace(raw)
		if m := headingRe.FindStringSubmatch(line); m != nil {
			if inSection && len(m[1]) <= level {
				inSection = false
			}
			if name := strings.ToLower(cleanText(m[2])); !inSection && (name == "seasons" || name == "series") {
				inSection, level = true, len(m[1])
			}
			continue
		}
		if !inSection {
			continue
		}
		for _, l := range pageLink.FindAllStringSubmatch(line, -1) {
			target := strings.TrimSpace(l[1])
			n := seasonNumber(l[2])
			if n == 0 {
				n = seasonNumber(target)
			}
			if n > 0 && !seen[n] {
				seen[n] = true
				out = append(out, SeasonLink{Season: n, Title: target})
			}
		}
	}
	slices.SortFunc(out, func(a, b SeasonLink) int { return a.Season - b.Season })
	return out
}
