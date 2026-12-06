package classify

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/prdlk/gh-stars/internal/store"
)

//go:embed rules.json
var rulesJSON []byte

type ruleSpec struct {
	Axis        string   `json:"axis"`
	Slug        string   `json:"slug"`
	Topics      []string `json:"topics"`
	Languages   []string `json:"languages"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	ReadmeTerms []string `json:"readme_terms"`
}

type rule struct {
	ruleSpec
	order     int
	topics    map[string]bool
	languages map[string]bool
	name      *regexp.Regexp
	desc      *regexp.Regexp
}

// phrase is a README term split into lower-case words.
type phrase struct {
	words []string
	rule  int
	id    int // index among the rule's terms
}

// Rules is the compiled rule set.
type Rules struct {
	Version int
	rules   []rule
	byFirst map[string][]phrase
}

// Rule points (PLAN.md section 6, Rule step).
const (
	ptsTopic     = 4
	ptsName      = 3
	ptsDesc      = 3
	ptsLanguage  = 1
	ptsReadmeMax = 3
	minPrimary   = 3
)

var (
	rulesOnce sync.Once
	rulesVal  *Rules
	rulesErr  error
)

// LoadRules compiles the embedded rule set once.
func LoadRules() (*Rules, error) {
	rulesOnce.Do(func() { rulesVal, rulesErr = parseRules(rulesJSON) })
	return rulesVal, rulesErr
}

func parseRules(b []byte) (*Rules, error) {
	var f struct {
		Version int        `json:"version"`
		Rules   []ruleSpec `json:"rules"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("rules.json: %w", err)
	}
	rs := &Rules{Version: f.Version, byFirst: map[string][]phrase{}}
	for i, s := range f.Rules {
		r := rule{ruleSpec: s, order: i, topics: map[string]bool{}, languages: map[string]bool{}}
		for _, t := range s.Topics {
			r.topics[strings.ToLower(t)] = true
		}
		for _, l := range s.Languages {
			r.languages[strings.ToLower(l)] = true
		}
		var err error
		if s.Name != "" {
			if r.name, err = regexp.Compile(s.Name); err != nil {
				return nil, fmt.Errorf("rule %s/%s name: %w", s.Axis, s.Slug, err)
			}
		}
		if s.Description != "" {
			if r.desc, err = regexp.Compile(s.Description); err != nil {
				return nil, fmt.Errorf("rule %s/%s description: %w", s.Axis, s.Slug, err)
			}
		}
		for j, term := range s.ReadmeTerms {
			w := words(term)
			if len(w) == 0 || len(w) > 3 {
				return nil, fmt.Errorf("rule %s/%s: readme term %q must have one to three words", s.Axis, s.Slug, term)
			}
			rs.byFirst[w[0]] = append(rs.byFirst[w[0]], phrase{words: w, rule: i, id: j})
		}
		rs.rules = append(rs.rules, r)
	}
	return rs, nil
}

// words splits s into lower-case runs of letters and digits.
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// Score returns the labels the rules give one repository. An axis whose best
// slug has fewer than 3 points has an empty primary.
func (rs *Rules) Score(in *store.ClassifyInput) store.Labels {
	points := make([]int, len(rs.rules))
	topics := map[string]bool{}
	for _, t := range in.Topics() {
		topics[strings.ToLower(t)] = true
	}
	lang := ""
	if in.PrimaryLanguage != nil {
		lang = strings.ToLower(*in.PrimaryLanguage)
	}
	desc := ""
	if in.Description != nil {
		desc = *in.Description
	}
	for i := range rs.rules {
		r := &rs.rules[i]
		for t := range topics {
			if r.topics[t] {
				points[i] += ptsTopic
				break
			}
		}
		if r.name != nil && r.name.MatchString(in.NameWithOwner) {
			points[i] += ptsName
		}
		if r.desc != nil && desc != "" && r.desc.MatchString(desc) {
			points[i] += ptsDesc
		}
		if lang != "" && r.languages[lang] {
			points[i] += ptsLanguage
		}
	}
	// README terms: one pass over the excerpt's words.
	if in.Excerpt != "" {
		found := map[[2]int]bool{}
		perRule := make([]int, len(rs.rules))
		toks := words(in.Excerpt)
		for i, w := range toks {
			for _, p := range rs.byFirst[w] {
				if i+len(p.words) > len(toks) || found[[2]int{p.rule, p.id}] {
					continue
				}
				match := true
				for k := 1; k < len(p.words); k++ {
					if toks[i+k] != p.words[k] {
						match = false
						break
					}
				}
				if match && perRule[p.rule] < ptsReadmeMax {
					found[[2]int{p.rule, p.id}] = true
					perRule[p.rule]++
				}
			}
		}
		for i, n := range perRule {
			points[i] += n
		}
	}
	var l store.Labels
	l.Category, l.Categories = rs.decide(store.AxisCategory, points)
	l.Domain, l.Domains = rs.decide(store.AxisDomain, points)
	return l
}

type scored struct {
	slug   string
	points int
	order  int
}

func (rs *Rules) decide(axis string, points []int) (string, []string) {
	best := map[string]scored{}
	for i := range rs.rules {
		r := &rs.rules[i]
		if r.Axis != axis || points[i] == 0 {
			continue
		}
		if cur, ok := best[r.Slug]; !ok || points[i] > cur.points {
			best[r.Slug] = scored{r.Slug, points[i], r.order}
		}
	}
	list := make([]scored, 0, len(best))
	for _, s := range best {
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].points != list[j].points {
			return list[i].points > list[j].points
		}
		return list[i].order < list[j].order
	})
	if len(list) == 0 || list[0].points < minPrimary {
		return "", nil
	}
	primary := list[0]
	var second []string
	for _, s := range list[1:] {
		if len(second) == 2 {
			break
		}
		if s.points >= minPrimary && 2*s.points >= primary.points {
			second = append(second, s.slug)
		}
	}
	return primary.slug, second
}

// ScoreAll scores inputs on GOMAXPROCS workers; result i belongs to input i.
func (rs *Rules) ScoreAll(ins []store.ClassifyInput) []store.Labels {
	out := make([]store.Labels, len(ins))
	workers := runtime.GOMAXPROCS(0)
	var wg sync.WaitGroup
	chunk := (len(ins) + workers - 1) / max(workers, 1)
	for w := 0; w < workers && w*chunk < len(ins); w++ {
		lo, hi := w*chunk, min((w+1)*chunk, len(ins))
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := lo; i < hi; i++ {
				out[i] = rs.Score(&ins[i])
			}
		}()
	}
	wg.Wait()
	return out
}
