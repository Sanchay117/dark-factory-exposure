package engine

// PkgVer is a package in its ecosystem and the version a deployment runs, as written.
type PkgVer struct {
	Ecosystem string
	Package   string
	Version   string
}

// Requirement is one requirement of a release: a package of the same ecosystem and a range.
type Requirement struct {
	Package string
	Range   RangeWire
}

// Release is one published release, its version as released; Requires is never nil.
type Release struct {
	Ecosystem, Package, Version string
	Day                         int
	Requires                    []Requirement
}

// Yank is a yank of a release; Version names the release as it was released.
type Yank struct {
	Ecosystem, Package, Version string
	Day                         int
}

// Freeze freezes a deployment on days From to Until.
type Freeze struct {
	DeploymentID     string
	From, Until, Day int
}

// RangeWire is a range as it travels: nil bounds are JSON null.
type RangeWire struct{ Introduced, Fixed *string }

// Advisory is a published advisory.
type Advisory struct {
	AdvisoryID, Ecosystem, Package     string
	Ranges                             []RangeWire
	Severity, Likelihood, PublishedDay int
	ExploitedDay                       *int
}

// Deployment is a deployment's record (spec §8).
type Deployment struct {
	DeploymentID, TeamID string
	Criticality          int
	Windows              []int
	Packages             []PkgVer // ecosystem, then package order
	LastScanDay          *int
}

// DeploymentInit is one deployment of a reset.
type DeploymentInit struct {
	DeploymentID, TeamID string
	Criticality          int
	Windows              []int
}

// Exposure is one open exposure (spec §9).
type Exposure struct {
	DeploymentID, AdvisoryID, Ecosystem, Package, Version string
	Via                                                   []string // never nil
	OpenedDay, FixBy                                      int
	Exploited, Overdue                                    bool
}

// Upgrade is one upgrade of a plan.
type Upgrade struct{ DeploymentID, Ecosystem, Package, Version string }

// Plan is a day's plan; Upgrades is never nil.
type Plan struct {
	Day, Slots int
	Upgrades   []Upgrade
}

// Summary is the fleet summary (spec §11).
type Summary struct {
	Day, OpenExposures, Overdue, ExploitedOpen int
	Risk                                       int64
}

// Err is a domain refusal; Code is the HTTP error code.
type Err struct {
	Code string
	Msg  string
}

func (e *Err) Error() string { return e.Code + ": " + e.Msg }

// Error codes.
const (
	CodeValidation       = "validation_failed"
	CodeNotFound         = "not_found"
	CodeAlreadyReleased  = "already_released"
	CodeAlreadyExists    = "already_exists"
	CodeAlreadyExploited = "already_exploited"
	CodeUnknownRelease   = "unknown_release"
	CodeAlreadyPlanned   = "already_planned"
	CodeAlreadyYanked    = "already_yanked"
)

func invalid(msg string) *Err  { return &Err{CodeValidation, msg} }
func notFound(msg string) *Err { return &Err{CodeNotFound, msg} }

// Limits from the spec.
const (
	MaxSlots       = 1000
	MaxRanges      = 10
	MaxRequires    = 10
	MaxSeverity    = 100
	MaxLikelihood  = 1000
	MinCriticality = 1
	MaxCriticality = 5
)

// ValidID reports whether s matches ^[A-Za-z0-9_.:-]{1,64}$.
func ValidID(s string) bool {
	if len(s) < 1 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '_' || c == '.' || c == ':' || c == '-') {
			return false
		}
	}
	return true
}

// ValidPackage reports whether s matches ^[a-z0-9][a-z0-9-]{0,63}$.
func ValidPackage(s string) bool {
	if len(s) < 1 || len(s) > 64 || s[0] == '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// FixBy is the fix-by day of an exposure opened on day opened (spec §9).
func FixBy(opened, severity int) int {
	switch {
	case severity >= 90:
		return opened + 7
	case severity >= 70:
		return opened + 30
	case severity >= 40:
		return opened + 90
	default:
		return opened + 180
	}
}

// Weight is an open exposure's weight on day d (spec §11).
func Weight(criticality, severity int, exploitedDay *int, d, fixBy int) int64 {
	w := int64(criticality) * int64(severity)
	if exploitedDay != nil && *exploitedDay <= d {
		w *= 10
	}
	if d > fixBy {
		w *= 5
	}
	return w
}
