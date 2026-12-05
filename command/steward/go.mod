module github.com/system-inc/steward-go/command/steward

go 1.27

require github.com/system-inc/steward-go v0.0.0

// This repository's steward is always built from the checkout it judges, never from a published version.
replace github.com/system-inc/steward-go => ../..
