package entry

// Check names which of the entry's promises a problem says it broke.
type Check string

// The entry's promises, in the order Problems checks them.
const (
	// CheckPresent is a file named steward at the root.
	CheckPresent Check = "Present"
	// CheckExecutable is that file executable, so `./steward` runs.
	CheckExecutable Check = "Executable"
	// CheckHelp is `./steward --help` exiting 0 and saying something on standard output.
	CheckHelp Check = "Help"
	// CheckUnknownCommand is a command the steward doesn't hold refused with 2 and named on standard error.
	CheckUnknownCommand Check = "UnknownCommand"
	// CheckExplain is `./steward explain --report Log` exiting 0 with a framed report that reads as Passed.
	CheckExplain Check = "Explain"
	// CheckArguments is a flag holding spaces and quotes reaching the steward whole.
	CheckArguments Check = "Arguments"
	// CheckToolchain is a toolchain the box lacks held, NotNow (75), with a line on standard error.
	CheckToolchain Check = "Toolchain"
	// CheckTree is the runs writing nothing in the tree.
	CheckTree Check = "Tree"
)
