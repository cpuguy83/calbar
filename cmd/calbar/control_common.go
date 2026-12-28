package main

var controlCommandMethods = map[string]string{
	"show":   "Show",
	"hide":   "Hide",
	"toggle": "Toggle",
	"search": "Search",
	"sync":   "Sync",
	"reload": "Reload",
	"quit":   "Quit",
}

var controlCommandNames = []string{
	"show",
	"hide",
	"toggle",
	"search",
	"sync",
	"reload",
	"quit",
}

var controlCommandDescriptions = map[string]string{
	"show":   "Show the configured CalBar UI",
	"hide":   "Hide the configured CalBar UI",
	"toggle": "Toggle the configured CalBar UI",
	"search": "Show the configured CalBar UI and focus search when supported",
	"sync":   "Trigger a calendar sync",
	"reload": "Reload the configuration file without restarting",
	"quit":   "Quit the running CalBar instance",
}
