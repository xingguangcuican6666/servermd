// serverctl — a zero-configuration manager for docker compose projects.
//
//	serverctl add ~/compose/grocy     # register a project directory
//	serverctl start grocy             # docker compose up -d, in that directory
//	serverctl list
//
// There are no unit files to write. A project is one line in
// ~/.config/serverctl/projects.json, created by `add`; everything else has a
// default, and the start command / working directory can be overridden with
// flags when a project is unusual.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"
)

const version = "0.5.1"

const (
	defStart = "docker compose up -d"
	defStop  = "docker compose down"
)

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@:-]*$`)

// Project is one registered compose project. Only Dir is required; the
// commands fall back to the compose defaults.
type Project struct {
	Name  string `json:"name"`
	Dir   string `json:"dir"`
	Start string `json:"start,omitempty"`
	Stop  string `json:"stop,omitempty"`
	Desc  string `json:"description,omitempty"`
}

func (p Project) startCmd() string {
	if p.Start != "" {
		return p.Start
	}
	return defStart
}

func (p Project) stopCmd() string {
	if p.Stop != "" {
		return p.Stop
	}
	return defaultStopCommand(p.startCmd())
}

type Config struct {
	RegistryFile string
	StateDir     string
	LogDir       string
}

type Registry struct {
	Projects []Project `json:"projects"`
}

// ---------------------------------------------------------------------------
// paths and registry

func homeDir() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

func loadConfig() Config {
	cfg := Config{}
	cfg.RegistryFile = envOr("SERVERCTL_CONFIG", filepath.Join(homeDir(), ".config", "serverctl", "projects.json"))
	cfg.StateDir = envOr("SERVERCTL_STATE_DIR", filepath.Join(homeDir(), ".local", "state", "serverctl"))
	cfg.LogDir = filepath.Join(cfg.StateDir, "logs")
	return cfg
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func (c Config) statePath(name string) string { return filepath.Join(c.StateDir, name+".json") }
func (c Config) logPath(name string) string   { return filepath.Join(c.LogDir, name+".log") }
func (c Config) pidPath(name string) string   { return filepath.Join(c.StateDir, name+".pid") }

func loadRegistry(cfg Config) (*Registry, error) {
	r := &Registry{}
	b, err := os.ReadFile(cfg.RegistryFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return r, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(b, r); err != nil {
		return nil, fmt.Errorf("%s: %v", cfg.RegistryFile, err)
	}
	return r, nil
}

// save writes atomically: a crash mid-write must not lose every project.
func (r *Registry) save(cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(cfg.RegistryFile), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(cfg.RegistryFile), ".projects-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), cfg.RegistryFile)
}

func (r *Registry) get(name string) (int, *Project) {
	for i := range r.Projects {
		if r.Projects[i].Name == name {
			return i, &r.Projects[i]
		}
	}
	return -1, nil
}

// resolve turns "" (or a missing name) into the only project there is.
func (r *Registry) resolve(name string) (*Project, error) {
	if name != "" {
		if _, p := r.get(name); p != nil {
			return p, nil
		}
		return nil, fmt.Errorf("no project named %q (see `serverctl list`)", name)
	}
	switch len(r.Projects) {
	case 0:
		return nil, errors.New("no projects yet — run `serverctl add DIR`")
	case 1:
		return &r.Projects[0], nil
	default:
		return nil, fmt.Errorf("%d projects registered — name one (see `serverctl list`)", len(r.Projects))
	}
}

// ---------------------------------------------------------------------------
// naming

func slugify(base string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(base) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '@':
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	s := strings.Trim(b.String(), "-.")
	if s == "" {
		s = "project"
	}
	return s
}

func expandPath(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		return filepath.Join(homeDir(), strings.TrimPrefix(p, "~"))
	}
	return p
}

// defaultStopCommand turns a compose start command into its matching "down".
func defaultStopCommand(start string) string {
	f := strings.Fields(start)
	if len(f) < 2 {
		return ""
	}
	var base []string
	if f[0] == "docker" && len(f) >= 3 && f[1] == "compose" {
		base = append(base, "docker", "compose")
		f = f[2:]
	} else if f[0] == "docker-compose" {
		base = append(base, "docker-compose")
		f = f[1:]
	} else {
		return ""
	}
	// Keep flags that identify the project, drop the subcommand and its args.
	var opts []string
	for i := 0; i < len(f); i++ {
		a := f[i]
		if !strings.HasPrefix(a, "-") {
			break
		}
		opts = append(opts, a)
		if a == "-f" || a == "-p" || a == "--file" || a == "--project-name" ||
			a == "--project-directory" || a == "--env-file" {
			if i+1 < len(f) {
				opts = append(opts, f[i+1])
				i++
			}
		}
	}
	return strings.Join(append(append(base, opts...), "down"), " ")
}

// ---------------------------------------------------------------------------
// runtime state

type State struct {
	Name    string    `json:"name"`
	PID     int       `json:"pid"`
	PGID    int       `json:"pgid"`
	Command string    `json:"command"`
	PWD     string    `json:"pwd"`
	Started time.Time `json:"started"`
	Exited  bool      `json:"exited"`
	Exit    int       `json:"exitCode"`
	Log     string    `json:"log"`
}

func (s *State) running() bool {
	if s == nil || s.Exited || s.PID <= 0 {
		return false
	}
	return processAlive(s.PID)
}

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	if err := p.Signal(syscall.Signal(0)); err != nil {
		return false
	}
	// A zombie answers signal 0 but is dead for our purposes.
	if stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		fields := strings.Fields(string(stat))
		if len(fields) > 2 && fields[2] == "Z" {
			return false
		}
	}
	return true
}

func readState(cfg Config, name string) *State {
	b, err := os.ReadFile(cfg.statePath(name))
	if err != nil {
		return nil
	}
	var s State
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	if s.Log == "" {
		s.Log = cfg.logPath(name)
	}
	if !s.Exited && !s.running() {
		// The start command detached; its exit was never observed by us.
		// Record it once so `status` says "exited" rather than "running".
		s.Exited = true
		s.Exit = -1
		writeState(cfg, &s)
	}
	return &s
}

func writeState(cfg Config, s *State) error {
	if err := os.MkdirAll(cfg.StateDir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(cfg.statePath(s.Name), append(b, '\n'), 0o644)
}

func removeState(cfg Config, name string) {
	os.Remove(cfg.statePath(name))
	os.Remove(cfg.pidPath(name))
}

// ---------------------------------------------------------------------------
// starting / stopping

type startOpts struct {
	Args       []string
	Foreground bool
}

func startProject(cfg Config, p *Project, opts startOpts) error {
	for _, d := range []string{cfg.StateDir, cfg.LogDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if st, err := os.Stat(p.Dir); err != nil {
		return fmt.Errorf("project dir: %w", err)
	} else if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", p.Dir)
	}

	argv := []string{"sh", "-c", p.startCmd(), "serverctl"}
	argv = append(argv, opts.Args...)

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = p.Dir
	cmd.Env = append(os.Environ(), "SERVERCTL_PROJECT="+p.Name)
	// Own session => its own process group, so stop signals the whole tree.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// Never hold the caller's stdin open for a daemonised child.
	cmd.Stdin = nil

	logPath := cfg.logPath(p.Name)
	header := fmt.Sprintf("=== %s start %s pwd=%s cmd=%s\n",
		time.Now().Format(time.RFC3339), p.Name, p.Dir, p.startCmd())

	var logFile *os.File
	if opts.Foreground {
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		os.Stdout.WriteString(header)
		os.Stdout.Sync()
	} else {
		var err error
		logFile, err = os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		defer logFile.Close()
		logFile.WriteString(header)
		// The child inherits the fd across exec, so it keeps logging after
		// this CLI exits.
		cmd.Stdout, cmd.Stderr = logFile, logFile
	}

	if err := cmd.Start(); err != nil {
		if logFile != nil {
			logFile.WriteString("=== failed: " + err.Error() + "\n")
		}
		return err
	}

	st := &State{
		Name:    p.Name,
		PID:     cmd.Process.Pid,
		PGID:    cmd.Process.Pid,
		Command: p.startCmd(),
		PWD:     p.Dir,
		Started: time.Now(),
		Log:     logPath,
	}
	if err := writeState(cfg, st); err != nil {
		cmd.Process.Kill()
		return err
	}
	os.WriteFile(cfg.pidPath(p.Name), []byte(fmt.Sprintf("%d\n", st.PID)), 0o644)

	if !opts.Foreground {
		fmt.Printf("Started %s (pid %d)\n", p.Name, st.PID)
		// Detach: the child lives in its own session, so it is reparented to
		// init when we exit and init reaps it. Release, don't Wait.
		cmd.Process.Release()
		return nil
	}

	// Foreground: Ctrl-C should stop the whole tree, not just our copy.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		terminate(cmd.Process.Pid)
	}()

	// `docker compose up -d` returns at once; that means the containers are
	// starting, not that this unit has exited. Report the containers instead
	// of printing "exited (code 0)", which would be misleading.
	if isDetachCommand(p.startCmd()) {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd.Wait()
		}()
		select {
		case <-sig:
			terminate(cmd.Process.Pid)
			wg.Wait()
			removeState(cfg, p.Name)
			return nil
		case <-time.After(3 * time.Second):
			os.Stdout.WriteString("Compose accepted the start (detached); containers keep running.\n")
			fmt.Printf("  `serverctl logs %s -f` for process output\n", p.Name)
			cmd.Process.Release()
			return nil
		}
	}

	code := 0
	if err := cmd.Wait(); err != nil {
		if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	fmt.Printf("=== %s exited %s (code %d)\n", p.Name, time.Now().Format(time.RFC3339), code)
	removeState(cfg, p.Name)
	if code != 0 {
		return fmt.Errorf("exited with code %d", code)
	}
	return nil
}

func terminate(pid int) {
	if pid <= 0 {
		return
	}
	// Negative pid == whole process group.
	syscall.Kill(-pid, syscall.SIGTERM)
	for i := 0; i < 50; i++ {
		if !processAlive(pid) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	syscall.Kill(-pid, syscall.SIGKILL)
}

func stopProject(cfg Config, p *Project) error {
	st := readState(cfg, p.Name)
	running := st != nil && st.running()
	if running {
		fmt.Printf("Stopping %s (pid %d)...\n", p.Name, st.PID)
		terminate(st.PID)
	}

	// The stop command runs even when no process is left: that is what brings
	// compose containers down when the start command was `docker compose up`.
	stop := p.stopCmd()
	if stop != "" {
		cmd := exec.Command("sh", "-c", stop)
		cmd.Dir = p.Dir
		cmd.Env = append(os.Environ(), "SERVERCTL_PROJECT="+p.Name)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil && running {
			return fmt.Errorf("%s: %w", stop, err)
		}
	} else if !running {
		fmt.Printf("%s is not running.\n", p.Name)
	}

	if st != nil && !st.Exited {
		st.Exited = true
		st.Exit = -1
		writeState(cfg, st)
	}
	if running || stop != "" {
		fmt.Printf("Stopped %s\n", p.Name)
	}
	return nil
}

// ---------------------------------------------------------------------------
// state rendering

// containerSet is the docker side of one project: the containers that exist,
// how they are doing, and whether docker could be asked at all.
type containerSet struct {
	cs    []container
	known bool
	sum   composeStatus
}

func (c containerSet) isActive() bool {
	return c.known && c.sum.running > 0
}

// describe renders one project. The process state from the pid file is only
// consulted when docker cannot answer — for `docker compose up -d` the
// containers, not the pid, are what is really running.
func describe(p *Project, st *State, cx containerSet) (active, sub, detail string) {
	procActive, procSub, procDetail := describeState(st)
	up := procActive == "active"
	if !cx.known {
		return procActive, procSub, procDetail
	}
	switch {
	case cx.isActive():
		detail := fmt.Sprintf("%d/%d containers up", cx.sum.running, cx.sum.total)
		if up {
			detail = fmt.Sprintf("pid %d · %s", st.PID, detail)
		}
		return "active", "running", detail
	case cx.sum.total > 0:
		if st != nil && !st.Exited {
			detail := fmt.Sprintf("%d/%d containers up", cx.sum.running, cx.sum.total)
			if up {
				detail += ", process alive"
				return "active", "starting", detail
			}
			return "inactive", "stopped", detail
		}
		what := "stopped"
		if cx.sum.exited > 0 && cx.sum.created == 0 {
			what = "exited"
		}
		return "inactive", what, plural(cx.sum.total, "container") + " stopped"
	}
	if up {
		return procActive, procSub, procDetail
	}
	return "inactive", "never run", ""
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func describeState(st *State) (active, sub, detail string) {
	if st == nil {
		return "inactive", "never run", ""
	}
	if st.running() {
		up := time.Since(st.Started).Round(time.Second)
		return "active", "running", fmt.Sprintf("pid %d, up %s", st.PID, up)
	}
	if st.Exited {
		code := "-"
		if st.Exit >= 0 {
			code = fmt.Sprint(st.Exit)
		}
		return "inactive", "exited", "exit " + code
	}
	return "inactive", "dead", ""
}

// containerState asks docker once for every registered project, so even
// `serverctl list` costs a single `docker ps`.
func containerState(reg *Registry) map[string]containerSet {
	out := make(map[string]containerSet, len(reg.Projects))
	cs, err := dockerContainers()
	if err != nil {
		for _, p := range reg.Projects {
			out[p.Name] = containerSet{}
		}
		return out
	}
	for _, p := range reg.Projects {
		mine, known := p.lookup(cs, true)
		out[p.Name] = containerSet{cs: mine, known: known, sum: summarize(mine)}
	}
	return out
}

func statusColor(s string) string {
	if os.Getenv("NO_COLOR") != "" || !isTerminal(os.Stdout) {
		return s
	}
	code := map[string]string{
		"active":   "\x1b[1;32m",
		"inactive": "\x1b[1;33m",
	}[s]
	if code == "" {
		return s
	}
	return code + s + "\x1b[0m"
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

// ---------------------------------------------------------------------------
// commands

type addOpts struct {
	Name  string
	Start string
	Stop  string
	PWD   string
	Desc  string
	Force bool
}

func cmdAdd(cfg Config, reg *Registry, dirArg string, o addOpts) error {
	dir := dirArg
	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		dir = cwd
	}
	dir = expandPath(dir)
	abs, err := filepath.Abs(dir)
	if err == nil {
		dir = abs
	}
	st, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}

	name := o.Name
	if name == "" {
		name = slugify(filepath.Base(dir))
	}
	if !nameRe.MatchString(name) {
		return fmt.Errorf("invalid name %q (use --name)", name)
	}

	pwd := dir
	if o.PWD != "" {
		pwd = expandPath(o.PWD)
		if a, err := filepath.Abs(pwd); err == nil {
			pwd = a
		}
	}

	i, existing := reg.get(name)
	if existing == nil {
		// A directory registered under another name is almost certainly a
		// typo rather than a second project; say so.
		for _, other := range reg.Projects {
			if other.Dir == pwd {
				return fmt.Errorf("%s is already registered as %q (use --name to add another)", pwd, other.Name)
			}
		}
	}
	if existing != nil && !o.Force {
		return fmt.Errorf("%s is already registered (%s); use --force to update it", name, existing.Dir)
	}

	start := o.Start
	if start == "" && existing != nil && existing.Start != "" {
		start = existing.Start
	}
	stop := o.Stop
	if stop == "" && existing != nil && existing.Stop != "" {
		stop = existing.Stop
	}
	// `docker compose up -f file -d` is a common slip, and compose itself
	// fails on it ("unknown shorthand flag"). Move such flags in front of the
	// subcommand at registration time so a later start just works.
	if start != "" {
		if fixed := fixComposeFlagOrder(start); fixed != start {
			fmt.Fprintf(os.Stderr, "note: compose flags must precede the subcommand: %s\n", fixed)
			start = fixed
		}
	}

	p := Project{Name: name, Dir: pwd, Start: start, Stop: stop, Desc: o.Desc}
	if i >= 0 {
		reg.Projects[i] = p
	} else {
		reg.Projects = append(reg.Projects, p)
	}
	if err := reg.save(cfg); err != nil {
		return err
	}

	if start == "" {
		if !hasComposeFile(pwd) {
			fmt.Fprintf(os.Stderr,
				"warning: no compose file in %s; `%s` will probably fail\n", pwd, defStart)
		}
	}
	if i >= 0 {
		fmt.Printf("Updated %s → %s\n", name, pwd)
	} else {
		fmt.Printf("Added %s → %s\n", name, pwd)
	}
	if cmd := p.startCmd(); cmd != defStart {
		fmt.Printf("  start: %s\n", cmd)
	}
	if pwd != dir {
		fmt.Printf("  pwd:   %s\n", pwd)
	}
	fmt.Printf("  next:  serverctl start %s\n", name)
	return nil
}

func hasComposeFile(dir string) bool {
	for _, f := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
		if st, err := os.Stat(filepath.Join(dir, f)); err == nil && !st.IsDir() {
			return true
		}
	}
	return false
}

// isDetachCommand reports whether the start command returns immediately while
// leaving the real work running elsewhere (compose's `up -d`).
func isDetachCommand(cmdLine string) bool {
	f := strings.Fields(cmdLine)
	for i, a := range f {
		if a == "up" && i+1 < len(f) {
			for _, b := range f[i+1:] {
				if b == "-d" || b == "--detach" {
					return true
				}
			}
			return false
		}
	}
	return false
}

func cmdRemove(cfg Config, reg *Registry, name string, force bool) error {
	i, p := reg.get(name)
	if p == nil {
		return fmt.Errorf("no project named %q", name)
	}
	if readState(cfg, name).running() {
		if !force {
			return fmt.Errorf("%s is running; stop it first or use --force", name)
		}
		stopProject(cfg, p)
	}
	reg.Projects = append(reg.Projects[:i], reg.Projects[i+1:]...)
	if err := reg.save(cfg); err != nil {
		return err
	}
	removeState(cfg, name)
	fmt.Printf("Removed %s (log kept at %s)\n", name, cfg.logPath(name))
	return nil
}

func cmdList(cfg Config, reg *Registry, all, full bool) error {
	ps := append([]Project(nil), reg.Projects...)
	sort.Slice(ps, func(i, j int) bool { return ps[i].Name < ps[j].Name })

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	if full {
		fmt.Fprintln(w, "NAME\tSTATE\tDIR\tSTART COMMAND")
	} else {
		fmt.Fprintln(w, "NAME\tSTATE")
	}
	containers := containerState(reg)
	shown := 0
	for _, p := range ps {
		active, sub, _ := describe(&p, readState(cfg, p.Name), containers[p.Name])
		if !all && active != "active" {
			continue
		}
		if full {
			fmt.Fprintf(w, "%s\t%s %s\t%s\t%s\n", p.Name, statusColor(active), sub, p.Dir, p.startCmd())
		} else {
			fmt.Fprintf(w, "%s\t%s %s\n", p.Name, statusColor(active), sub)
		}
		shown++
	}
	w.Flush()

	if len(reg.Projects) == 0 {
		fmt.Println("No projects yet. Run: serverctl add DIR")
		return nil
	}
	if shown == 0 {
		fmt.Println("Nothing running (use --all).")
	}
	return nil
}

func cmdStatus(cfg Config, reg *Registry, name string) error {
	p, err := reg.resolve(name)
	if err != nil {
		return err
	}
	st := readState(cfg, p.Name)
	cx := containerState(reg)[p.Name]
	active, sub, detail := describe(p, st, cx)
	fmt.Printf("%s (%s %s)\n", p.Name, statusColor(active), sub)
	if detail != "" {
		fmt.Printf("  %s\n", detail)
	}
	fmt.Printf("  dir:   %s\n", p.Dir)
	fmt.Printf("  start: %s\n", p.startCmd())
	if stop := p.stopCmd(); stop != "" {
		fmt.Printf("  stop:  %s\n", stop)
	}
	if fixed := fixComposeFlagOrder(p.startCmd()); fixed != p.startCmd() {
		fmt.Printf("  warn:  compose flags must precede the subcommand, so this start will fail\n")
		fmt.Printf("         fix: serverctl add %s --force --start '%s'\n", p.Dir, fixed)
	}
	if p.Desc != "" {
		fmt.Printf("  desc:  %s\n", p.Desc)
	}
	fmt.Printf("  log:   %s\n", cfg.logPath(p.Name))
	return nil
}

func cmdShow(cfg Config, reg *Registry, name string) error {
	p, err := reg.resolve(name)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(p, "", "  ")
	fmt.Println(string(b))
	return nil
}

type logsOpts struct {
	Follow bool
	Lines  int
}

func cmdLogs(cfg Config, reg *Registry, name string, o logsOpts) error {
	p, err := reg.resolve(name)
	if err != nil {
		return err
	}
	return showLog(cfg.logPath(p.Name), o.Follow, o.Lines)
}

func showLog(path string, follow bool, n int) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("no log yet for this project (%s)", path)
		}
		return err
	}
	if n > 0 {
		os.Stdout.Write(tailLines(data, n))
	} else {
		os.Stdout.Write(data)
	}
	if !follow {
		return nil
	}

	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	offset := int64(len(data))
	buf := make([]byte, 32*1024)
	for {
		read, rerr := f.ReadAt(buf, offset)
		if read > 0 {
			os.Stdout.Write(buf[:read])
			offset += int64(read)
			continue
		}
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return rerr
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func tailLines(data []byte, n int) []byte {
	lines := 0
	for i := len(data) - 1; i >= 0; i-- {
		if data[i] == '\n' {
			if i == len(data)-1 {
				continue
			}
			lines++
			if lines == n {
				return data[i+1:]
			}
		}
	}
	return data
}

// ---------------------------------------------------------------------------
// argument helpers

// splitUnitArgs splits `[--flags] NAME [ARGS...]`. Flags are only recognised
// before the name; everything after it belongs to the start command, so
// compose flags need no escaping. A leading "--" before ARGS is dropped.
func splitUnitArgs(args []string) (flags []string, name string, rest []string) {
	for i, a := range args {
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			continue
		}
		name = a
		rest = args[i+1:]
		break
	}
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}
	return flags, name, rest
}

// firstPositional lets `add DIR -n NAME` work: the dir is lifted out before
// the flag package (which would stop at the first non-flag argument) sees it.
func firstPositional(args []string, fs *flag.FlagSet) string {
	dirArg := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		dirArg = args[0]
		args = args[1:]
	}
	fs.Parse(args)
	if dirArg == "" && fs.NArg() > 0 {
		dirArg = fs.Arg(0)
	}
	return dirArg
}

// firstArg returns the first argument, or "" — for commands that take no flags.
func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return strings.TrimPrefix(args[0], "-")
}

func usage() {
	fmt.Print(`serverctl — easy docker compose project manager

Usage:
  serverctl                       Show all projects
  serverctl add [DIR] [-n NAME] [--start CMD] [--stop CMD]
                   [--pwd DIR] [-d TEXT] [--force]
                                 Register DIR (default: current directory)
  serverctl start [NAME] [--foreground] [-- ARGS...]
                                 Start a project in the background
  serverctl stop [NAME]           Stop it, then run the compose stop command
  serverctl restart [NAME]        Stop then start
  serverctl pull [NAME] [-a] [--check] [--dry-run]
                                 Pull newer images and recreate the containers.
                                 -a every running project, --check report only,
                                 --dry-run show the compose commands
  serverctl list [-a] [-l]        List projects (-a all, -l full details)
  serverctl status [NAME]         Show one project's state
  serverctl logs [NAME] [-f] [-n N]
                                 Show or follow the log
  serverctl show [NAME]           Print the registered entry (JSON)
  serverctl rm NAME [--force]     Unregister a project
  serverctl cd [NAME]             Print its directory (cd "$(serverctl cd NAME)")
  serverctl discover [--add]     Show compose projects docker runs but you
                                 have not registered (--add registers them)
  serverctl path                  Print the registry file
  serverctl completion [SHELL]    Print a completion script (fish, bash, zsh)
  serverctl version               Print version

NAME may be omitted when exactly one project is registered.

Defaults: start = "` + defStart + `", stop = "` + defStop + `",
directory = the one you registered. Override them with add's flags when a
project is unusual; no config file needs to be written by hand.

Projects: ~/.config/serverctl/projects.json  (SERVERCTL_CONFIG)
State:    ~/.local/state/serverctl           (SERVERCTL_STATE_DIR)
`)
}

// ---------------------------------------------------------------------------
// main

func main() {
	cfg := loadConfig()
	reg, err := loadRegistry(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "serverctl: %v\n", err)
		os.Exit(1)
	}

	if len(os.Args) < 2 {
		if err := cmdList(cfg, reg, true, false); err != nil {
			fmt.Fprintf(os.Stderr, "serverctl: %v\n", err)
			os.Exit(1)
		}
		return
	}
	cmd := os.Args[1]
	args := os.Args[2:]

	switch cmd {
	case "__complete":
		cmdComplete(reg, args)
		return

	case "completion":
		if err := cmdCompletion(firstArg(args)); err != nil {
			errExit(err)
		}

	case "help", "-h", "--help":
		usage()

	case "version", "--version":
		fmt.Println("serverctl " + version)

	case "path":
		fmt.Println(cfg.RegistryFile)

	case "discover":
		errExit(cmdDiscover(cfg, reg, hasFlag(args, "--add")))

	case "add":
		fs := flag.NewFlagSet("add", flag.ExitOnError)
		o := addOpts{}
		fs.StringVar(&o.Name, "n", "", "project name (default: directory name)")
		fs.StringVar(&o.Name, "name", "", "project name (default: directory name)")
		fs.StringVar(&o.Start, "start", "", "start command (default: "+defStart+")")
		fs.StringVar(&o.Stop, "stop", "", "stop command (default: derived from start)")
		fs.StringVar(&o.PWD, "pwd", "", "working directory (default: DIR)")
		fs.StringVar(&o.Desc, "d", "", "description")
		fs.StringVar(&o.Desc, "description", "", "description")
		fs.BoolVar(&o.Force, "force", false, "update an existing project")
		dirArg := firstPositional(args, fs)
		if err := cmdAdd(cfg, reg, dirArg, o); err != nil {
			fmt.Fprintf(os.Stderr, "serverctl: %v\n", err)
			os.Exit(1)
		}

	case "rm", "remove", "delete":
		fs := flag.NewFlagSet("rm", flag.ExitOnError)
		force := fs.Bool("force", false, "stop the project if it is running")
		fs.BoolVar(force, "f", false, "stop the project if it is running")
		flags, name, _ := splitUnitArgs(args)
		fs.Parse(flags)
		if name == "" {
			name = fs.Arg(0)
		}
		var err error
		if name == "" {
			var p *Project
			if p, err = reg.resolve(""); err == nil {
				name = p.Name
			}
		}
		if err == nil {
			err = cmdRemove(cfg, reg, name, *force)
		}
		errExit(err)

	case "list", "ls":
		fs := flag.NewFlagSet("list", flag.ExitOnError)
		all := fs.Bool("all", false, "include inactive projects")
		fs.BoolVar(all, "a", false, "include inactive projects")
		full := fs.Bool("full", false, "more columns")
		fs.BoolVar(full, "l", false, "more columns")
		fs.Parse(args)
		errExit(cmdList(cfg, reg, *all, *full))

	case "status":
		fs := flag.NewFlagSet("status", flag.ExitOnError)
		flags, name, _ := splitUnitArgs(args)
		fs.Parse(flags)
		errExit(cmdStatus(cfg, reg, name))

	case "show", "cat":
		flags, name, _ := splitUnitArgs(args)
		_ = flags
		errExit(cmdShow(cfg, reg, name))

	case "cd":
		flags, name, _ := splitUnitArgs(args)
		_ = flags
		p, err := reg.resolve(name)
		if err != nil {
			errExit(err)
		}
		fmt.Println(p.Dir)

	case "start", "up":
		fs := flag.NewFlagSet("start", flag.ExitOnError)
		fg := fs.Bool("foreground", false, "run attached to the terminal")
		fs.BoolVar(fg, "attach", false, "run attached to the terminal")
		flags, name, rest := splitUnitArgs(args)
		fs.Parse(flags)
		p, err := reg.resolve(name)
		if err != nil {
			errExit(err)
		}
		if readState(cfg, p.Name).running() || containerState(reg)[p.Name].isActive() {
			fmt.Fprintf(os.Stderr, "serverctl: %s is already running\n", p.Name)
			os.Exit(1)
		}
		errExit(startProject(cfg, p, startOpts{Args: rest, Foreground: *fg}))

	case "stop", "down":
		fs := flag.NewFlagSet("stop", flag.ExitOnError)
		flags, name, _ := splitUnitArgs(args)
		fs.Parse(flags)
		p, err := reg.resolve(name)
		if err != nil {
			errExit(err)
		}
		errExit(stopProject(cfg, p))

	case "restart":
		fs := flag.NewFlagSet("restart", flag.ExitOnError)
		fg := fs.Bool("foreground", false, "run attached to the terminal")
		fs.BoolVar(fg, "attach", false, "run attached to the terminal")
		flags, name, rest := splitUnitArgs(args)
		fs.Parse(flags)
		p, err := reg.resolve(name)
		if err != nil {
			errExit(err)
		}
		if err := stopProject(cfg, p); err != nil {
			errExit(err)
		}
		errExit(startProject(cfg, p, startOpts{Args: rest, Foreground: *fg}))

	case "pull", "update":
		o := pullOpts{}
		args = pullFlags(&o, args)
		// `pull -a` takes no name; otherwise the first word names a project.
		name, rest := "", args
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			name, rest = args[0], args[1:]
		}
		if len(rest) > 0 {
			errExit(fmt.Errorf("pull takes no arguments after the project name (got %q)", rest[0]))
		}
		errExit(cmdPull(reg, name, o))

	case "logs", "log":
		fs := flag.NewFlagSet("logs", flag.ExitOnError)
		o := logsOpts{}
		fs.BoolVar(&o.Follow, "f", false, "follow output")
		fs.BoolVar(&o.Follow, "follow", false, "follow output")
		fs.IntVar(&o.Lines, "n", 20, "lines to show (0 = all)")
		flags, name, _ := splitUnitArgs(args)
		fs.Parse(flags)
		errExit(cmdLogs(cfg, reg, name, o))

	default:
		fmt.Fprintf(os.Stderr, "serverctl: unknown command %q\n\n", cmd)
		usage()
		os.Exit(1)
	}
}

func hasFlag(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

// cmdDiscover lists compose projects docker is running that are not in the
// registry — the reverse direction of `list`, for projects started by hand.
func cmdDiscover(cfg Config, reg *Registry, addThem bool) error {
	cs, err := dockerContainers()
	if err != nil {
		return fmt.Errorf("cannot ask docker: %v", err)
	}
	found := discover(cs)
	var unknown []Discovered
	for _, d := range found {
		if !registered(reg, d) {
			unknown = append(unknown, d)
		}
	}
	if len(unknown) == 0 {
		fmt.Println("Every running compose project is already registered.")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSTATE\tDIR")
	for _, d := range unknown {
		state := "stopped"
		if d.Running {
			state = "running"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", d.Name, state, d.Dir)
	}
	w.Flush()
	if !addThem {
		fmt.Println("\nadd them with: serverctl discover --add")
		return nil
	}
	for _, d := range unknown {
		if err := cmdAdd(cfg, reg, d.Dir, addOpts{Name: d.Name}); err != nil {
			fmt.Fprintf(os.Stderr, "serverctl: %s: %v\n", d.Name, err)
		}
	}
	return nil
}

func registered(reg *Registry, d Discovered) bool {
	for _, p := range reg.Projects {
		if p.Dir == d.Dir || p.key().name == composeProjectName(d.Dir) {
			return true
		}
	}
	return false
}

func errExit(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "serverctl: %v\n", err)
		os.Exit(1)
	}
}
