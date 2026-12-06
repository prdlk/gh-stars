package classify

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// CleanerVersion is the version of Clean. Raising it makes the next write
// command recompute every excerpt.
const CleanerVersion = 1

// ExcerptRunes is the maximum length of an excerpt.
const ExcerptRunes = 4000

var (
	htmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	htmlBlocks  = []*regexp.Regexp{
		regexp.MustCompile(`(?is)<picture\b.*?</picture\s*>`),
		regexp.MustCompile(`(?is)<svg\b.*?</svg\s*>`),
		regexp.MustCompile(`(?is)<video\b.*?</video\s*>`),
		regexp.MustCompile(`(?is)<img\b[^>]*>`),
	}
	htmlTag     = regexp.MustCompile(`</?[a-zA-Z][^>]*>`)
	linkedImage = regexp.MustCompile(`\[!\[[^\]]*\]\([^)]*\)\]\([^)]*\)`)
	mdImage     = regexp.MustCompile(`!\[[^\]]*\](\([^)]*\)|\[[^\]]*\])`)
	mdLink      = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	bareURL     = regexp.MustCompile(`https?://[^\s)>\]]+`)
	headingLine = regexp.MustCompile(`^(#{1,6})\s`)
	dropHeading = regexp.MustCompile(`(?i)^#{1,6}\s*(license|licence|contribut\w*|sponsors?|backers|code of conduct|acknowledge?ments?|changelog|table of contents|contents|star history)\b`)
	fenceLine   = regexp.MustCompile("^\\s*(```|~~~)")
)

// Clean turns README text into the excerpt the classifier reads (cleaner version 1).
func Clean(s string) string {
	// 1. Line endings and front matter.
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	if strings.HasPrefix(s, "---\n") {
		if i := strings.Index(s[4:], "\n---"); i >= 0 {
			rest := s[4+i+4:]
			if j := strings.IndexByte(rest, '\n'); j >= 0 {
				s = rest[j+1:]
			} else {
				s = ""
			}
		}
	}
	// 2. HTML.
	s = htmlComment.ReplaceAllString(s, "")
	for _, re := range htmlBlocks {
		s = re.ReplaceAllString(s, "")
	}
	s = htmlTag.ReplaceAllString(s, "")
	// 3. Markdown images, links, URLs.
	s = linkedImage.ReplaceAllString(s, "")
	s = mdImage.ReplaceAllString(s, "")
	s = mdLink.ReplaceAllString(s, "$1")
	s = bareURL.ReplaceAllString(s, "")

	// 4-6. Code fences, dropped sections, blank lines.
	var b strings.Builder
	inFence, fenceKept := false, 0
	skipLevel := 0 // heading level of the section being dropped; 0 = none
	blank := true
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if fenceLine.MatchString(line) {
			inFence = !inFence
			fenceKept = 0
			continue
		}
		if inFence {
			if skipLevel > 0 || fenceKept >= 3 {
				continue
			}
			fenceKept++
		} else if m := headingLine.FindStringSubmatch(line); m != nil {
			level := len(m[1])
			if skipLevel > 0 && level <= skipLevel {
				skipLevel = 0
			}
			if skipLevel == 0 && dropHeading.MatchString(line) {
				skipLevel = level
			}
		}
		if skipLevel > 0 {
			continue
		}
		if line == "" {
			if !blank {
				b.WriteByte('\n')
			}
			blank = true
			continue
		}
		blank = false
		b.WriteString(line)
		b.WriteByte('\n')
	}
	out := strings.TrimSpace(b.String())
	// 7. Cut at a line boundary.
	if utf8.RuneCountInString(out) <= ExcerptRunes {
		return out
	}
	cut := runePrefix(out, ExcerptRunes)
	if i := strings.LastIndexByte(cut, '\n'); i > 0 {
		cut = cut[:i]
	}
	return strings.TrimSpace(cut)
}

// runePrefix returns the first n runes of s.
func runePrefix(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// TruncateBytes cuts s to at most n bytes at a rune boundary.
func TruncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
