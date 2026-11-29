// docker.go — ask the docker CLI which compose containers exist.
//
// Processes started with `docker compose up -d` exit immediately, so the
// recorded pid says nothing about whether the containers still run. The
// containers themselves are the real state; this file reads it in one
// `docker ps` call and maps it onto registered projects.
package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// projectKey is how a project is identified to docker: the compose project
// name plus absolute paths of the compose files it was started with.
type projectKey struct {
	name  string
	files map[string]bool
}

func newProjectKey(name string, files ...string) projectKey {
	k := projectKey{name: name, files: map[string]bool{}}
	for _, f := range files {
		if f != "" {
			k.files[f] = true
		}
	}
	return k
}

// same reports whether a container belongs to this project. Docker records
// the compose project name and the absolute config files, so an exact name
// match is enough on its own; the file overlap covers explicit -p names too.
func (k projectKey) same(ck projectKey) bool {
	if k.name == "" || ck.name != k.name {
		return false
	}
	if len(k.files) == 0 || len(ck.files) == 0 {
		return true
	}
	for f := range k.files {
		if ck.files[f] {
			return true
		}
	}
	return false
}

type container struct {
	Name    string `json:"Names"`
	State   string `json:"State"`
	Status  string `json:"Status"`
	Project string `json:"Label"`
	Workdir string `json:"Workdir"`
	Config  string `json:"ConfigFiles"`
	Created int64  `json:"CreatedAt"`
}

// dockerContainers lists all containers, compose ones included. An error
// means the state is unknown (no docker binary, daemon down, no $DOCKER_HOST).
func dockerContainers() ([]container, error) {
	const format = `{{.Names}}` + "\t" +
		`{{.State}}` + "\t" +
		`{{.Status}}` + "\t" +
		`{{.Label "com.docker.compose.project"}}` + "\t" +
		`{{.Label "com.docker.compose.project.working_dir"}}` + "\t" +
		`{{.Label "com.docker.compose.project.config_files"}}` + "\t" +
		`{{.CreatedAt}}`
	cmd := exec.Command("docker", "ps", "-a", "--format", format)
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var cs []container
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		cs = append(cs, container{
			Name:    at(f, 0),
			State:   at(f, 1),
			Status:  at(f, 2),
			Project: at(f, 3),
			Workdir: at(f, 4),
			Config:  at(f, 5),
			Created: createdUnix(at(f, 6)),
		})
	}
	return cs, nil
}

func at(f []string, i int) string {
	if i < len(f) {
		return f[i]
	}
	return ""
}

// createdUnix parses docker's "2026-11-29 03:11:23 +0800 CST" timestamp.
func createdUnix(s string) int64 {
	for _, layout := range []string{"2006-01-02 15:04:05 -0700 MST", "2006-01-02 15:04:05 -0700"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Unix()
		}
	}
	return 0
}

func (c container) files() []string {
	if c.Config == "" {
		return nil
	}
	return strings.Split(c.Config, ",")
}

// composeProjectName mirrors compose's own default: the directory name,
// lowercased, with runs of unsupported characters collapsed to "-".
func composeProjectName(dir string) string {
	return slugify(filepath.Base(dir))
}

// composeFlags returns the flags before the compose subcommand.
func composeFlags(startCmd string) []string {
	f := strings.Fields(startCmd)
	switch {
	case len(f) >= 3 && f[0] == "docker" && f[1] == "compose":
		f = f[2:]
	case len(f) >= 2 && f[0] == "docker-compose":
		f = f[1:]
	default:
		return nil
	}
	var out []string
	for i := 0; i < len(f); i++ {
		a := f[i]
		if !strings.HasPrefix(a, "-") {
			break
		}
		out = append(out, a)
		if isComposeValueFlag(a) && i+1 < len(f) {
			out = append(out, f[i+1])
			i++
		}
	}
	return out
}

// composeGlobals are the compose flags that must come before the subcommand.
// Putting them after it (`up -f file -d`) is a common slip, and compose then
// fails with "unknown shorthand flag" because the flag never reaches it.
var composeGlobals = map[string]bool{
	"-f": true, "--file": true,
	"-p": true, "--project-name": true,
	"--project-directory": true, "--env-file": true, "--profile": true,
	"--ansi": true, "--parallel": true, "--compatibility": true,
}

// fixComposeFlagOrder moves misplaced global flags back in front of the
// compose subcommand, leaving the rest of the line alone. Anything that is
// not a compose invocation comes back unchanged.
func fixComposeFlagOrder(cmdLine string) string {
	f := strings.Fields(cmdLine)
	var head, rest []string
	switch {
	case len(f) >= 3 && f[0] == "docker" && f[1] == "compose":
		head, rest = f[:2], f[2:]
	case len(f) >= 1 && f[0] == "docker-compose":
		head, rest = f[:1], f[1:]
	default:
		return cmdLine
	}
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return cmdLine // no subcommand to anchor on
	}
	sub, args := rest[0], rest[1:]
	var globals []string
	kept := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			kept = append(kept, a)
			continue
		}
		if eq := strings.Index(a, "="); eq > 0 && composeGlobals[a[:eq]] {
			globals = append(globals, a)
			continue
		}
		if composeGlobals[a] {
			globals = append(globals, a)
			if i+1 < len(args) {
				globals = append(globals, args[i+1])
				i++
			}
			continue
		}
		kept = append(kept, a)
	}
	out := append(append(append(head, globals...), sub), kept...)
	return strings.Join(out, " ")
}

func isComposeValueFlag(a string) bool {
	switch a {
	case "-f", "-p", "--file", "--project-name", "--project-directory", "--env-file", "--profile", "--ansi":
		return true
	}
	return false
}

// composeBase is the command prefix that identifies this project: the
// compose binary plus its project flags, without the subcommand — so
// `docker compose up -d` becomes `docker compose`, and a project started with
// `-f docker-compose.local.yml` keeps that file in every derived command.
func (p Project) composeBase() string {
	flags := composeFlags(p.startCmd())
	var base []string
	f := strings.Fields(p.startCmd())
	switch {
	case len(f) >= 2 && f[0] == "docker" && f[1] == "compose":
		base = append(base, "docker", "compose")
	case len(f) >= 1 && f[0] == "docker-compose":
		base = append(base, "docker-compose")
	default:
		return ""
	}
	return strings.Join(append(base, flags...), " ")
}

// isComposeProject reports whether this project is started by compose at all.
func isComposeProject(p Project) bool {
	f := strings.Fields(p.startCmd())
	return (len(f) >= 2 && f[0] == "docker" && f[1] == "compose") ||
		(len(f) >= 1 && f[0] == "docker-compose")
}

// key resolves what docker would call this project's containers.
func (p Project) key() projectKey {
	name := composeProjectName(p.Dir)
	var files []string
	flags := composeFlags(p.startCmd())
	for i := 0; i < len(flags); i++ {
		switch flags[i] {
		case "-p", "--project-name":
			if i+1 < len(flags) {
				name = flags[i+1]
				i++
			}
		case "-f", "--file":
			if i+1 < len(flags) {
				files = append(files, absJoin(p.Dir, flags[i+1]))
				i++
			}
		}
	}
	if len(files) == 0 {
		// Compose's own default file names.
		for _, f := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
			files = append(files, filepath.Join(p.Dir, f))
		}
	}
	return newProjectKey(name, files...)
}

func absJoin(dir, file string) string {
	if strings.HasPrefix(file, "/") {
		return file
	}
	return filepath.Join(dir, file)
}

// composeStatus is what the containers say about one registered project.
type composeStatus struct {
	total, running, exited, created int
	newest                          int64
}

// lookup finds the containers of a project. known is false when docker
// could not be asked at all, so callers can distinguish "no containers"
// from "state unknown".
func (p Project) lookup(cs []container, dockerOK bool) (mine []container, known bool) {
	if !dockerOK || !isComposeProject(p) {
		return nil, false
	}
	want := p.key()
	for _, c := range cs {
		if want.same(newProjectKey(c.Project, c.files()...)) {
			mine = append(mine, c)
		}
	}
	return mine, true
}

func summarize(cs []container) composeStatus {
	var s composeStatus
	for _, c := range cs {
		s.total++
		if c.Created > s.newest {
			s.newest = c.Created
		}
		switch c.State {
		case "running":
			s.running++
		case "created", "restarting":
			s.created++
		default: // exited, dead, paused
			s.exited++
		}
	}
	return s
}

// imageRef is what a container was created from: where the image came from
// and the digest docker recorded at that moment.
type imageRef struct {
	ref    string
	digest string
}

// containerImages asks docker which image each container runs and the digest
// of that image, so it can be compared with what the registry has now.
func containerImages(names []string) (map[string]imageRef, error) {
	out := map[string]imageRef{}
	if len(names) == 0 {
		return out, nil
	}
	args := append([]string{"inspect", "--format",
		`{{.Name}}` + "\t" + `{{.Config.Image}}` + "\t" + `{{.Image}}`}, names...)
	cmd := exec.Command("docker", args...)
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	b, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(strings.TrimSpace(line), "\t")
		if len(f) != 3 {
			continue
		}
		out[strings.TrimPrefix(f[0], "/")] = imageRef{ref: f[1], digest: f[2]}
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// discovery for `serverctl discover`

// Discovered is a compose project found by running docker, not registered yet.
type Discovered struct {
	Name    string
	Dir     string
	Running bool
	Count   int
}

// discover groups running compose containers by project and turns each into
// a registerable project (named after the directory, as add would).
func discover(cs []container) []Discovered {
	byProject := map[string]*Discovered{}
	var order []string
	for _, c := range cs {
		if c.Project == "" {
			continue
		}
		d, ok := byProject[c.Project]
		if !ok {
			dir := c.Workdir
			if dir == "" {
				dir = filepath.Dir(strings.Split(c.files()[0], ",")[0])
			}
			d = &Discovered{Name: slugify(filepath.Base(dir)), Dir: dir}
			byProject[c.Project] = d
			order = append(order, c.Project)
		}
		d.Count++
		if c.State == "running" {
			d.Running = true
		}
	}
	out := make([]Discovered, 0, len(order))
	for _, k := range order {
		out = append(out, *byProject[k])
	}
	return out
}
