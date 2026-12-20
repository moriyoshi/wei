package api

import "strings"

// DaemonOwnedPrefix begins the name of an "environment" that the daemon keeps for instances it made for itself and that belong to
// no person: the machines that build the boxes of the catalog, and later those of plugins. ValidName refuses ':', so no environment
// that a person can name (REST, Vagrantfile, launch form, CLI) can have such a name, and the services that key their state by
// environment (egress rules, questions, lookups, the audit) can't mix a person's state with the daemon's.
const DaemonOwnedPrefix = "daemon:"

// DaemonOwned is the name of the daemon-owned environment for a kind of owner, such as "catalog-build". The kind must be a valid name.
func DaemonOwned(kind string) string { return DaemonOwnedPrefix + kind }

// IsDaemonOwned says whether env names a daemon-owned environment. Such a name never reaches a person's API: the routes check
// names with ValidName and refuse it, and the views of an environment are not made for it.
func IsDaemonOwned(env string) bool { return strings.HasPrefix(env, DaemonOwnedPrefix) }
