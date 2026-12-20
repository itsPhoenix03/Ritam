package config

import "fmt"

// ReviewPowerShell says how the review reads PowerShell: a PowerShell tool
// call, powershell -Command "..." in a bash command, -EncodedCommand once
// decoded, and the .ps1 scripts a call runs.
//
// With Parser builtin (the default) it is read by ritam's own parser
// alone. With pwsh it is also read by PowerShell's own parser, in a helper
// process ritam keeps running (pwsh when it is on the PATH, else Windows
// PowerShell). That second reading only adds: a command it finds that
// ritam's parser missed is checked too, and a parse error it reports is
// asked about. A call the helper cannot read in time is read by ritam's
// parser alone.
//
// A project may turn the second reading on; turning it off when the
// global settings turn it on is held back.
type ReviewPowerShell struct {
	// Parser is builtin or pwsh.
	Parser string `yaml:"parser"`
}

// The values of review.powershell.parser.
const (
	PowerShellBuiltin = "builtin"
	PowerShellPwsh    = "pwsh"
)

func defaultReviewPowerShell() ReviewPowerShell {
	return ReviewPowerShell{Parser: PowerShellBuiltin}
}

// UsesPwsh reports whether PowerShell's own parser reads PowerShell too.
func (p ReviewPowerShell) UsesPwsh() bool { return p.Parser == PowerShellPwsh }

func (p ReviewPowerShell) validate() []error {
	switch p.Parser {
	case PowerShellBuiltin, PowerShellPwsh:
		return nil
	}
	return []error{fmt.Errorf("config: review.powershell.parser must be %s or %s, got %q",
		PowerShellBuiltin, PowerShellPwsh, p.Parser)}
}

// restrictPowerShell holds back a project's turning off the second reading
// the global settings turn on: it would leave unseen what only
// PowerShell's parser finds. Turning it on is the project's to choose: the
// reading only adds to the review, and the program it runs is the
// PowerShell on the PATH, which the project does not name.
func (c *Config) restrictPowerShell(global ReviewPowerShell, hold func(string)) {
	if global.UsesPwsh() && !c.Review.PowerShell.UsesPwsh() {
		hold("review.powershell.parser")
		c.Review.PowerShell.Parser = PowerShellPwsh
	}
}
