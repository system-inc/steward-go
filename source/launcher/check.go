package launcher

// Check names which of the launch's promises a problem says it broke.
type Check string

// The launch's promises, in the order Problems checks them, each named as nexus's StewardLaunchCheck.ts names it.
const (
	// CheckPresent is one way to launch the steward at the root: a steward tool line in go.mod, no root `steward` that
	// is no folder, no TypeScript steward beside the tool line, and a go.mod and package.json that read.
	CheckPresent Check = "Present"
	// CheckScript is package.json's `steward` script, when the root holds a package.json, being the one door a
	// TypeScript steward is launched by: exactly `node <steward file>`, with no top-level `steward` field beside it, and no
	// Steward.ts at the root that no script launches.
	CheckScript Check = "Script"
	// CheckHelp is `go tool steward --help` exiting 0 and saying something on standard output.
	CheckHelp Check = "Help"
	// CheckUnknownCommand is a command the steward doesn't hold refused with 2 and named on standard error.
	CheckUnknownCommand Check = "UnknownCommand"
	// CheckDescribe is `go tool steward describe --report Log` exiting 0 with a framed report that reads as Passed.
	CheckDescribe Check = "Describe"
	// CheckArguments is a flag holding spaces and quotes reaching the steward whole.
	CheckArguments Check = "Arguments"
	// CheckTree is the runs writing nothing in the tree but the root's `.cache`.
	CheckTree Check = "Tree"
)
