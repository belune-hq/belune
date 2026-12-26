// Package dbengine holds facts about the managed database engines that more than
// one package needs.
package dbengine

// DefaultVersions is the image tag each engine gets when none is named. Its keys are
// the managed engines.
var DefaultVersions = map[string]string{
	"postgres": "16",
	"mysql":    "8",
	"redis":    "7",
	"mongo":    "7",
}
