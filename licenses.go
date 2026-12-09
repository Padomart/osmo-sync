// Package osmosync holds the license texts of osmo-sync, so that the binary can carry
// them (osmo-sync licenses). The library is package pkg/osmo.
package osmosync

import _ "embed"

// License is the MIT license of osmo-sync (LICENSE).
//
//go:embed LICENSE
var License string

// ThirdParty are the notices for material from other protocol projects
// (THIRD_PARTY_LICENSES).
//
//go:embed THIRD_PARTY_LICENSES
var ThirdParty string

// ThirdPartyGo are the licenses of the Go standard library and of the Go modules
// compiled into the binaries (THIRD_PARTY_LICENSES_GO, made by make licenses).
//
//go:embed THIRD_PARTY_LICENSES_GO
var ThirdPartyGo string
