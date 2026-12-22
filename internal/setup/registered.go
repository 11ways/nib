package setup

import (
	"path/filepath"
	"regexp"

	"github.com/11ways/nib/internal/providers"
)

// ConfigFolder is Claude Code's config folder: what CLAUDE_CONFIG_DIR names, else ~/.claude.
func ConfigFolder(home string, env func(string) string) string {
	if dir := env("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	return filepath.Join(home, ".claude")
}

// registryFile is the file Claude Code keeps user-scope and local-scope MCP servers in: beside the config folder by default, inside a named one.
func registryFile(home string, env func(string) string) string {
	if dir := env("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, ".claude.json")
	}
	return filepath.Join(home, ".claude.json")
}

// Scope is where Claude Code keeps an MCP server registration.
type Scope string

const (
	ScopeLocal   Scope = "local"
	ScopeProject Scope = "project"
	ScopeUser    Scope = "user"
)

// Registration is one place Claude Code starts nib from: its program and arguments but for the providers it hosts, those, and the variables
// it sets, as written.
type Registration struct {
	Scope   Scope
	File    string
	Command []string
	Hosts   []providers.Spec
	Env     map[string]string
}

// reference is a variable Claude Code puts into a registration's values: ${NAME}, or ${NAME:-DEFAULT} for one that may be unset.
var reference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// Getenv is the environment nib gets from the registration over env, what Claude Code has.
func (r Registration) Getenv(env func(string) string) func(string) string {
	return func(name string) string {
		value, ok := r.Env[name]
		if !ok {
			return env(name)
		}
		return reference.ReplaceAllStringFunc(value, func(text string) string {
			parts := reference.FindStringSubmatch(text)
			if set := env(parts[1]); set != "" {
				return set
			}
			return parts[2]
		})
	}
}

// Starts is the program file the registration runs, links followed, or why there is none.
func (r Registration) Starts() (string, error) { return resolve(r.Command[0]) }

// Registrations are the ones that apply in directory, the one Claude Code uses first; one of a remote server is no nib of this machine.
func Registrations(directory, home string, env func(string) string) []Registration {
	registry := registryFile(home, env)
	shared := filepath.Join(directory, ".mcp.json")
	user, local := registrations(registry, "nib")
	project, _ := registrations(shared, "nib")
	var found []Registration
	for _, place := range []struct {
		scope  Scope
		file   string
		server object
	}{{ScopeLocal, registry, local[directory]}, {ScopeProject, shared, project}, {ScopeUser, registry, user}} {
		if place.server == nil {
			continue
		}
		words, isLocal := program(place.server)
		rest, hosts := split(words)
		if !isLocal || len(rest) == 0 {
			continue
		}
		variables := map[string]string{}
		if given, _ := place.server.get("env"); given != nil {
			if block, _ := given.(object); block != nil {
				for _, name := range block.keys {
					value, _ := block.get(name)
					if text, isText := value.(string); isText {
						variables[name] = text
					}
				}
			}
		}
		found = append(found, Registration{place.scope, place.file, rest, hosts, variables})
	}
	return found
}
