package toolchain

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// triple is a major.minor.patch release number.
type triple [3]int

// noCeiling stands for "no upper bound": above every release number.
var noCeiling = triple{math.MaxInt, 0, 0}

func (v triple) cmp(w triple) int { return slices.Compare(v[:], w[:]) }

func (v triple) String() string { return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]) }

// bump returns the first release past every one that shares v's first n parts.
func (v triple) bump(n int) triple {
	out := triple{}
	copy(out[:n], v[:n])
	out[n-1]++
	return out
}

// span is the half-open interval [lo, hi) of release numbers.
type span struct{ lo, hi triple }

// nodeRange is a union of spans, the set of Node releases a pin allows. Every
// npm range form reduces to one, which is what lets two pins be intersected
// rather than only tested one version at a time.
type nodeRange []span

func (r nodeRange) contains(v triple) bool {
	return slices.ContainsFunc(r, func(s span) bool { return s.lo.cmp(v) <= 0 && v.cmp(s.hi) < 0 })
}

// intersect returns the releases both ranges allow; empty when there are none.
func (r nodeRange) intersect(o nodeRange) nodeRange {
	var out nodeRange
	for _, a := range r {
		for _, b := range o {
			s := span{lo: a.lo, hi: a.hi}
			if b.lo.cmp(s.lo) > 0 {
				s.lo = b.lo
			}
			if b.hi.cmp(s.hi) < 0 {
				s.hi = b.hi
			}
			if s.lo.cmp(s.hi) < 0 {
				out = append(out, s)
			}
		}
	}
	return out.merged()
}

// merged sorts the spans and joins those that touch, so two ranges that allow
// the same releases are equal.
func (r nodeRange) merged() nodeRange {
	slices.SortFunc(r, func(a, b span) int { return a.lo.cmp(b.lo) })
	var out nodeRange
	for _, s := range r {
		if n := len(out); n > 0 && s.lo.cmp(out[n-1].hi) <= 0 {
			if s.hi.cmp(out[n-1].hi) > 0 {
				out[n-1].hi = s.hi
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

// hasFloor reports whether every alternative starts somewhere. A range open at
// the bottom (`<25`, `*`) names no lowest major to install, so it can narrow
// another pin but cannot be one.
func (r nodeRange) hasFloor() bool {
	return !slices.ContainsFunc(r, func(s span) bool { return s.lo == triple{} })
}

// single returns the one release the range allows, when it allows exactly one.
func (r nodeRange) single() (triple, bool) {
	if len(r) != 1 || r[0].hi != r[0].lo.bump(3) {
		return triple{}, false
	}
	return r[0].lo, true
}

const partialPattern = `v?((?:0|[1-9]\d{0,8}|[xX*])(?:\.(?:0|[1-9]\d{0,8}|[xX*])){0,2})`

var (
	comparatorRE = regexp.MustCompile(`^(>=|<=|>|<|=|\^|~>|~)?` + partialPattern + `$`)
	hyphenRE     = regexp.MustCompile(`^` + partialPattern + `\s+-\s+` + partialPattern + `$`)
	// operatorGapRE finds the space npm allows between an operator and its
	// version: `>= 24`.
	operatorGapRE = regexp.MustCompile(`(>=|<=|>|<|=|\^|~>|~)\s+`)
	nvmrcRE       = regexp.MustCompile(`^v?\d{1,9}(\.\d{1,9}){0,2}$`)
	releaseRE     = regexp.MustCompile(`^v?(\d{1,9})\.(\d{1,9})\.(\d{1,9})$`)
)

// partial is a version with its trailing parts possibly left out: `24`,
// `22.3`, `22.x`. known counts the parts that were written.
type partial struct {
	v     triple
	known int
}

func parsePartial(s string) partial {
	var p partial
	for _, part := range strings.Split(s, ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			break // x, X or *: it and everything after it is open
		}
		p.v[p.known] = n
		p.known++
	}
	return p
}

// ceil is the first release past everything p matches.
func (p partial) ceil() triple {
	if p.known == 0 {
		return noCeiling
	}
	return p.v.bump(p.known)
}

// comparatorSpan turns one operator and version into the releases it allows,
// by npm's rules for partial versions. lo == hi means none.
func comparatorSpan(op string, p partial) span {
	switch op {
	case ">=":
		return span{p.v, noCeiling}
	case ">":
		return span{p.ceil(), noCeiling}
	case "<":
		return span{triple{}, p.v}
	case "<=":
		return span{triple{}, p.ceil()}
	case "~", "~>":
		if p.known > 2 {
			return span{p.v, p.v.bump(2)}
		}
		return span{p.v, p.ceil()}
	case "^":
		// A caret holds the first non-zero part still.
		for i := 0; i < p.known; i++ {
			if p.v[i] != 0 {
				return span{p.v, p.v.bump(i + 1)}
			}
		}
		return span{p.v, p.ceil()}
	default:
		return span{p.v, p.ceil()}
	}
}

// parseNodeRange reads an npm range. Anything it does not understand is an
// error, never "any version", and so is a range no release can satisfy.
func parseNodeRange(text string) (nodeRange, error) {
	var out nodeRange
	for _, alt := range strings.Split(text, "||") {
		r, err := parseAlternative(strings.TrimSpace(alt))
		if err != nil {
			return nil, err
		}
		out = append(out, r...)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%q allows no version", text)
	}
	return out.merged(), nil
}

func parseAlternative(alt string) (nodeRange, error) {
	if m := hyphenRE.FindStringSubmatch(alt); m != nil {
		from := nodeRange{{parsePartial(m[1]).v, noCeiling}}
		return from.intersect(nodeRange{{triple{}, parsePartial(m[2]).ceil()}}), nil
	}
	fields := strings.Fields(operatorGapRE.ReplaceAllString(alt, "$1"))
	if len(fields) == 0 {
		return nil, fmt.Errorf("an empty range names no version")
	}
	out := nodeRange{{triple{}, noCeiling}}
	for _, f := range fields {
		m := comparatorRE.FindStringSubmatch(f)
		if m == nil {
			return nil, fmt.Errorf("%q is not a version range dross can read", f)
		}
		out = out.intersect(nodeRange{comparatorSpan(m[1], parsePartial(m[2]))})
	}
	return out, nil
}

// parseNvmrc reads .nvmrc content: one version, whole or partial. nvm's
// aliases (`node`, `lts/*`) move with time, so they pin nothing and are errors.
func parseNvmrc(body string) (text string, r nodeRange, err error) {
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		line, _, _ = strings.Cut(line, "#")
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		return "", nil, fmt.Errorf("it must hold exactly one version, and holds %d", len(lines))
	}
	if !nvmrcRE.MatchString(lines[0]) {
		return "", nil, fmt.Errorf("%q is not a version number", lines[0])
	}
	r, err = parseNodeRange(lines[0])
	return lines[0], r, err
}

func parseRelease(version string) (triple, bool) {
	m := releaseRE.FindStringSubmatch(strings.TrimSpace(version))
	if m == nil {
		return triple{}, false
	}
	var v triple
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1]) // nine digits at most, so it always fits
	}
	return v, true
}
