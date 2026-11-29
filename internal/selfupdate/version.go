package selfupdate

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Version is a parsed semantic version as adhoc tags it (vMAJOR.MINOR.PATCH
// with an optional -prerelease and +build), plus the `git describe` form
// of a development build (v0.8.0-3-gabc1234[-dirty]), which sorts after
// its base release and before the next one.
type Version struct {
	Major, Minor, Patch int
	Pre                 []string // prerelease identifiers; nil for a release
	Dev                 bool     // git describe build ahead of the base tag
}

var (
	semverRe   = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)
	describeRe = regexp.MustCompile(`^[0-9]+-g[0-9a-f]{4,40}(?:-dirty)?$|^dirty$`)
)

// ParseVersion parses s ("v0.9.0", "0.9.0", "v1.0.0-rc.1",
// "v0.8.0-3-gabc1234-dirty").
func ParseVersion(s string) (Version, error) {
	m := semverRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return Version{}, fmt.Errorf("invalid version %q", s)
	}
	var v Version
	v.Major, _ = strconv.Atoi(m[1])
	v.Minor, _ = strconv.Atoi(m[2])
	v.Patch, _ = strconv.Atoi(m[3])
	if pre := m[4]; pre != "" {
		if describeRe.MatchString(pre) {
			v.Dev = true
		} else {
			v.Pre = strings.Split(pre, ".")
			for _, id := range v.Pre {
				if id == "" {
					return Version{}, fmt.Errorf("invalid version %q", s)
				}
			}
		}
	}
	return v, nil
}

// String formats v as a tag (without build metadata).
func (v Version) String() string {
	s := fmt.Sprintf("v%d.%d.%d", v.Major, v.Minor, v.Patch)
	if len(v.Pre) > 0 {
		s += "-" + strings.Join(v.Pre, ".")
	}
	if v.Dev {
		s += "-dev"
	}
	return s
}

// Compare returns -1, 0 or +1 as v sorts before, equal to or after w,
// following semver precedence (a prerelease sorts before its release);
// a Dev build sorts after its base release.
func (v Version) Compare(w Version) int {
	for _, d := range [...]int{v.Major - w.Major, v.Minor - w.Minor, v.Patch - w.Patch} {
		if d != 0 {
			return sign(d)
		}
	}
	if r, s := v.rank(), w.rank(); r != s {
		return sign(r - s)
	}
	if len(v.Pre) == 0 {
		return 0
	}
	for i := 0; i < len(v.Pre) && i < len(w.Pre); i++ {
		if c := comparePreID(v.Pre[i], w.Pre[i]); c != 0 {
			return c
		}
	}
	return sign(len(v.Pre) - len(w.Pre))
}

// rank orders the kinds sharing one MAJOR.MINOR.PATCH.
func (v Version) rank() int {
	switch {
	case v.Dev:
		return 2
	case len(v.Pre) == 0:
		return 1
	default:
		return 0
	}
}

func comparePreID(a, b string) int {
	an, aerr := strconv.ParseUint(a, 10, 64)
	bn, berr := strconv.ParseUint(b, 10, 64)
	switch {
	case aerr == nil && berr == nil:
		switch {
		case an < bn:
			return -1
		case an > bn:
			return 1
		}
		return 0
	case aerr == nil:
		return -1 // numeric identifiers sort before alphanumeric ones
	case berr == nil:
		return 1
	}
	return strings.Compare(a, b)
}

// CompareVersions parses and compares a and b (see Version.Compare).
func CompareVersions(a, b string) (int, error) {
	va, err := ParseVersion(a)
	if err != nil {
		return 0, err
	}
	vb, err := ParseVersion(b)
	if err != nil {
		return 0, err
	}
	return va.Compare(vb), nil
}

func sign(d int) int {
	switch {
	case d < 0:
		return -1
	case d > 0:
		return 1
	}
	return 0
}
