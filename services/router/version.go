package main

import "github.com/drewkidwell/mads/pkg/buildinfo"

// version is this build's stamped version (pkg/buildinfo; scripts/version.sh
// stamps it at link time, "unstamped" otherwise).
var version = buildinfo.Version()
