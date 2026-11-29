// Shell completion.
//
// The candidates are computed here, in Go, and the three shell scripts below
// only forward the command line to `serverctl __complete`. One source of truth
// means `serverctl start <TAB>` knows about the registry, and the same answer
// goes to fish, bash and zsh.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// cand is one completion: the value inserted and the description shown.
type cand struct {
	val, desc string
}

var subcmds = []cand{
	{"add", "register a project directory"},
	{"start", "start a project"},
	{"stop", "stop a project and bring its containers down"},
	{"restart", "stop then start"},
	{"pull", "pull newer images and recreate the containers"},
	{"status", "show one project's state"},
	{"list", "list projects"},
	{"logs", "show or follow a project's log"},
	{"show", "print the registered entry (JSON)"},
	{"cd", "print a project's directory"},
	{"rm", "unregister a project"},
	{"discover", "find compose projects docker runs but you have not registered"},
	{"path", "print the registry file"},
	{"completion", "print a shell completion script"},
	{"version", "print the version"},
	{"help", "show usage"},
}

var shellCands = []cand{
	{"fish", "fish completion"},
	{"bash", "bash completion"},
	{"zsh", "zsh completion"},
}

// Compose subcommands offered after `serverctl start NAME -- `.
var composeSubcmds = []cand{
	{"up", "create and start containers"},
	{"down", "stop and remove containers"},
	{"ps", "list containers"},
	{"logs", "view container output"},
	{"restart", "restart containers"},
	{"stop", "stop containers"},
	{"start", "start containers"},
	{"pull", "pull images"},
	{"build", "build images"},
	{"exec", "run a command in a running container"},
	{"run", "run a one-off command"},
	{"config", "validate and print the compose file"},
}

// nameTaking maps every spelling of a subcommand to the one whose flags apply.
var nameTaking = map[string]string{
	"start": "start", "up": "start",
	"stop": "stop", "down": "stop",
	"restart": "restart",
	"pull":    "pull", "update": "pull",
	"status": "status",
	"logs":   "logs", "log": "logs",
	"show": "show", "cat": "show",
	"cd": "cd",
	"rm": "rm", "remove": "rm", "delete": "rm",
}

var flagSets = map[string][]cand{
	"add": {
		{"-n", "project name (default: directory name)"},
		{"--name", "project name (default: directory name)"},
		{"--start", "start command"},
		{"--stop", "stop command"},
		{"--pwd", "working directory"},
		{"-d", "description"},
		{"--description", "description"},
		{"-f", "update an existing project"},
		{"--force", "update an existing project"},
	},
	"pull": {
		{"-a", "every running project"},
		{"--all", "every running project"},
		{"--check", "report which images are behind, change nothing"},
		{"-n", "show the compose commands, run nothing"},
		{"--dry-run", "show the compose commands, run nothing"},
	},
	"start": {
		{"--foreground", "stay attached to the terminal"},
		{"--attach", "stay attached to the terminal"},
		{"--", "forward the rest as arguments to the start command"},
	},
	"restart": {
		{"--foreground", "stay attached to the terminal"},
		{"--attach", "stay attached to the terminal"},
		{"--", "forward the rest as arguments to the start command"},
	},
	"logs": {
		{"-f", "follow output"},
		{"--follow", "follow output"},
		{"-n", "number of lines"},
	},
	"list": {
		{"-a", "include inactive projects"},
		{"--all", "include inactive projects"},
		{"-l", "more columns"},
		{"--full", "more columns"},
	},
	"rm": {
		{"-f", "stop it if it is running"},
		{"--force", "stop it if it is running"},
	},
}

func isProgramName(s string) bool {
	return s == "serverctl" || strings.HasSuffix(s, "/serverctl")
}

// completeCandidates returns the completions for a command line. args are the
// words before the cursor plus the (possibly empty) word being completed.
func completeCandidates(reg *Registry, args []string) []cand {
	if len(args) == 0 {
		args = []string{""}
	}
	cur := args[len(args)-1]
	prev := append([]string(nil), args[:len(args)-1]...)
	if len(prev) > 0 && isProgramName(prev[0]) {
		prev = prev[1:]
	}

	// The first non-flag word names the subcommand; everything after it is
	// that subcommand's own arguments.
	sub, rest := "", prev
	for i, a := range prev {
		if strings.HasPrefix(a, "-") {
			continue
		}
		sub, rest = a, prev[i+1:]
		break
	}

	if sub == "" {
		if strings.HasPrefix(cur, "-") {
			return nil
		}
		return filterCands(subcmds, cur)
	}

	canon, takesName := nameTaking[sub]
	if takesName {
		if lastArg(rest) == "-n" {
			return nil // `logs -n N`
		}
		if strings.HasPrefix(cur, "-") {
			return filterCands(flagSets[canon], cur)
		}
		if canon == "start" || canon == "restart" {
			if i := indexOf(rest, "--"); i >= 0 {
				if len(rest[i+1:]) > 0 {
					return nil
				}
				return filterCands(composeSubcmds, cur)
			}
		}
		if hasPositional(rest) {
			return nil
		}
		return filterCands(projectCands(reg), cur)
	}

	switch sub {
	case "add":
		if strings.HasPrefix(cur, "-") {
			return filterCands(flagSets["add"], cur)
		}
		if last := lastArg(rest); last == "--pwd" {
			return completeDir(cur)
		}
		if hasPositional(rest) {
			return nil
		}
		return completeDir(cur)
	case "completion":
		if strings.HasPrefix(cur, "-") || len(rest) > 0 {
			return nil
		}
		return filterCands(shellCands, cur)
	case "discover":
		if strings.HasPrefix(cur, "-") {
			return filterCands([]cand{{"--add", "register every discovered project"}}, cur)
		}
		return nil
	}
	return nil
}

func indexOf(xs []string, want string) int {
	for i, x := range xs {
		if x == want {
			return i
		}
	}
	return -1
}

func lastArg(xs []string) string {
	if len(xs) == 0 {
		return ""
	}
	return xs[len(xs)-1]
}

// hasPositional reports whether a word was already given. Values of flags
// (`-n 20`) look like positionals too; being slightly conservative here only
// means one tab press repeats itself.
func hasPositional(xs []string) bool {
	for i, x := range xs {
		if x == "--" {
			_ = i
			return true
		}
		if !strings.HasPrefix(x, "-") {
			return true
		}
	}
	return false
}

func filterCands(list []cand, prefix string) []cand {
	var out []cand
	seen := map[string]bool{}
	for _, c := range list {
		if !strings.HasPrefix(c.val, prefix) || seen[c.val] {
			continue
		}
		seen[c.val] = true
		out = append(out, c)
	}
	return out
}

func projectCands(reg *Registry) []cand {
	out := make([]cand, 0, len(reg.Projects))
	for _, p := range reg.Projects {
		desc := p.Desc
		if desc == "" {
			desc = p.Dir
		}
		out = append(out, cand{p.Name, desc})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].val < out[j].val })
	return out
}

// completeDir lists subdirectories matching the typed prefix, keeping the
// prefix in its original form (~ or relative) so the inserted text is natural.
func completeDir(prefix string) []cand {
	read := prefix
	tilde := strings.HasPrefix(read, "~")
	if tilde {
		read = expandPath(read)
	}
	parent, base := filepath.Split(read)
	if parent == "" {
		parent = "."
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil
	}
	var out []cand
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), base) {
			continue
		}
		if base == "" && strings.HasPrefix(e.Name(), ".") {
			continue
		}
		var val string
		if tilde {
			rel, err := filepath.Rel(homeDir(), filepath.Join(parent, e.Name()))
			if err != nil {
				continue
			}
			val = filepath.Join("~", rel)
		} else if parent == "." {
			val = e.Name()
		} else {
			val = filepath.Join(parent, e.Name())
		}
		out = append(out, cand{val + string(filepath.Separator), "directory"})
	}
	return out
}

func cmdCompletion(shell string) error {
	if shell == "" {
		shell = filepath.Base(os.Getenv("SHELL"))
	}
	shell = strings.TrimPrefix(shell, "-")
	switch shell {
	case "fish":
		fmt.Print(fishCompletion)
	case "bash":
		fmt.Print(bashCompletion)
	case "zsh":
		fmt.Print(zshCompletion)
	default:
		return fmt.Errorf("unknown shell %q (want fish, bash or zsh)", shell)
	}
	return nil
}

func cmdComplete(reg *Registry, args []string) {
	for _, c := range completeCandidates(reg, args) {
		if c.desc != "" {
			fmt.Printf("%s\t%s\n", c.val, c.desc)
		} else {
			fmt.Println(c.val)
		}
	}
}

const fishCompletion = `# fish completion for serverctl
# install:  serverctl completion fish > ~/.config/fish/completions/serverctl.fish
function __serverctl_complete
    set -l toks (commandline -opc)
    set -l cur (commandline -ct)
    if not set -q cur[1]
        set cur ''
    end
    serverctl __complete $toks "$cur" 2>/dev/null
end

complete -c serverctl -f -a '(__serverctl_complete)'
`

const bashCompletion = `# bash completion for serverctl
# install:  serverctl completion bash > ~/.local/share/bash-completion/completions/serverctl
_serverctl() {
    local line
    COMPREPLY=()
    while IFS= read -r line; do
        [ -n "$line" ] || continue
        COMPREPLY+=("${line%%$'\t'*}")
    done < <(serverctl __complete "${COMP_WORDS[@]:0:COMP_CWORD+1}" 2>/dev/null)
}
complete -o bashdefault -o default -F _serverctl serverctl
`

const zshCompletion = `#compdef serverctl
# install:  serverctl completion zsh > "${fpath[1]}/_serverctl"
_serverctl() {
    local -a cands
    local val desc
    while IFS=$'\t' read -r val desc; do
        [ -n "$val" ] || continue
        if [ -n "$desc" ]; then
            cands+=("$val:$desc")
        else
            cands+=("$val")
        fi
    done < <(serverctl __complete "${(@)words[1,CURRENT]}" 2>/dev/null)
    _describe -t values 'serverctl' cands || _files
}

if [ "$funcstack[1]" = "_serverctl" ]; then
    _serverctl "$@"
else
    compdef _serverctl serverctl
fi
`
