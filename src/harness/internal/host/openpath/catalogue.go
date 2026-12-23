package openpath

import (
	"context"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// PathArg is the argument of an operator entry the directory replaces; without
// it the directory is the last argument.
const PathArg = "{path}"

// probeOutput bounds what a probe program may write.
const probeOutput = 64 << 10

// Entry is one application of the catalogue and the ways to find it, tried in
// the order of the fields.
type Entry struct {
	App
	// Files are places the program is usually installed at; %NAME% is replaced
	// by the variable, and an entry with an unset one is passed over.
	Files []string
	// Commands are program names looked up on the PATH.
	Commands []string
	// AppPath is the program's file name under the Windows "App Paths" keys.
	AppPath string
	// Desktop is the id of a desktop entry (without ".desktop").
	Desktop string
	// Bundle is the macOS bundle identifier, and Bundles its usual places.
	Bundle  string
	Bundles []string
	// Args are the program's fixed arguments before the directory.
	Args []string
	// Refuse are characters the program would read as syntax in a directory.
	Refuse string
	// AnyExit is a program whose exit code says nothing (Explorer exits with 1).
	AnyExit bool
}

// located is an entry with the program found for it: the locator.
type located struct {
	Entry
	argv []string
}

// with is the locator's argument list for dir.
func (l located) with(dir string) []string {
	argv := slices.Clone(l.argv)
	if i := slices.Index(argv, PathArg); i > 0 {
		argv[i] = dir
		return argv
	}
	return append(argv, dir)
}

// catalogue is the built-in entries of goos.
func catalogue(goos string) []Entry {
	code := App{"vscode", "Visual Studio Code", Editor}
	cursor := App{"cursor", "Cursor", Editor}
	zed := App{"zed", "Zed", Editor}
	switch goos {
	case "windows":
		return []Entry{
			{App: code, AppPath: "Code.exe", Files: []string{`%LOCALAPPDATA%\Programs\Microsoft VS Code\Code.exe`, `%PROGRAMFILES%\Microsoft VS Code\Code.exe`}},
			{App: cursor, AppPath: "Cursor.exe", Files: []string{`%LOCALAPPDATA%\Programs\cursor\Cursor.exe`}},
			// Windows Terminal reads ";" as the start of another command.
			{App: App{"windows-terminal", "Windows Terminal", Terminal}, Files: []string{`%LOCALAPPDATA%\Microsoft\WindowsApps\wt.exe`}, Args: []string{"-d"}, Refuse: ";"},
			{App: App{"explorer", "File Explorer", FileManager}, Files: []string{`%SYSTEMROOT%\explorer.exe`}, Refuse: ",", AnyExit: true},
		}
	case "darwin":
		return []Entry{
			{App: code, Bundle: "com.microsoft.VSCode", Bundles: []string{"/Applications/Visual Studio Code.app", "%HOME%/Applications/Visual Studio Code.app"}},
			{App: cursor, Bundle: "com.todesktop.230313mzl4w4u92", Bundles: []string{"/Applications/Cursor.app"}},
			{App: zed, Bundle: "dev.zed.Zed", Bundles: []string{"/Applications/Zed.app"}},
			{App: App{"iterm", "iTerm", Terminal}, Bundle: "com.googlecode.iterm2", Bundles: []string{"/Applications/iTerm.app"}},
			{App: App{"terminal", "Terminal", Terminal}, Bundle: "com.apple.Terminal", Bundles: []string{"/System/Applications/Utilities/Terminal.app"}},
			{App: App{"finder", "Finder", FileManager}, Files: []string{"/usr/bin/open"}, Args: []string{"-b", "com.apple.finder"}},
		}
	}
	return []Entry{
		{App: code, Commands: []string{"code"}, Desktop: "code"},
		{App: App{"vscodium", "VSCodium", Editor}, Commands: []string{"codium"}, Desktop: "codium"},
		{App: cursor, Commands: []string{"cursor"}, Desktop: "cursor"},
		{App: zed, Commands: []string{"zed", "zeditor"}, Desktop: "dev.zed.Zed"},
		{App: App{"gnome-terminal", "Terminal", Terminal}, Commands: []string{"gnome-terminal"}, Args: []string{"--working-directory"}},
		{App: App{"konsole", "Konsole", Terminal}, Commands: []string{"konsole"}, Args: []string{"--workdir"}},
		{App: App{"file-manager", "File manager", FileManager}, Commands: []string{"xdg-open"}},
	}
}

// locateAll is the entries whose program is on this machine, in catalogue order;
// the probe programs of one look share the ProbeTimeout each.
func (s *Opener) locateAll(ctx context.Context) []located {
	var found []located
	for _, e := range s.o.Catalogue {
		if slices.ContainsFunc(found, func(l located) bool { return l.ID == e.ID }) {
			s.o.Log("host/openpath: a second entry %q is ignored", e.ID)
			continue
		}
		if argv := s.locate(ctx, e); argv != nil {
			found = append(found, located{Entry: e, argv: append(argv, e.Args...)})
		}
	}
	return found
}

func (s *Opener) locate(ctx context.Context, e Entry) []string {
	for _, f := range e.Files {
		if p, ok := s.expand(f); ok && isProgram(p) {
			return []string{p}
		}
	}
	for _, c := range e.Commands {
		if p, err := subprocess.Lookup(c, s.env); err == nil && isProgram(p) {
			return []string{p}
		}
	}
	if e.AppPath != "" {
		if p := s.appPath(ctx, e.AppPath); p != "" {
			return []string{p}
		}
	}
	if e.Desktop != "" {
		if argv := s.desktop(e.Desktop); argv != nil {
			return argv
		}
	}
	if e.Bundle != "" {
		if b := s.bundle(ctx, e); b != "" {
			return []string{"/usr/bin/open", "-a", b}
		}
	}
	return nil
}

// expand replaces %NAME% in p; false when one is unset or p is not absolute.
func (s *Opener) expand(p string) (string, bool) {
	for {
		before, rest, ok := strings.Cut(p, "%")
		if !ok {
			return filepath.Clean(p), filepath.IsAbs(p)
		}
		name, after, ok := strings.Cut(rest, "%")
		v := s.env.Get(name)
		if !ok || v == "" || strings.Contains(v, "%") {
			return "", false
		}
		p = before + v + after
	}
}

// isProgram reports whether p is a file this system runs: elsewhere than on
// Windows a regular file with an execute bit, there one with a program's
// extension, not a batch file, whose arguments cmd.exe would parse. A Windows app alias (wt.exe) is a reparse point Stat cannot follow,
// so its own entry is enough.
func isProgram(p string) bool {
	fi, err := os.Lstat(p)
	if err != nil {
		return false
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		if fi, err = os.Stat(p); err != nil {
			return false
		}
	}
	if runtime.GOOS == "windows" {
		return fi.Mode().Type()&^os.ModeIrregular == 0 &&
			slices.Contains([]string{".exe", ".com"}, strings.ToLower(filepath.Ext(p)))
	}
	return fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0
}

// probe runs a system program that answers where an application is; a failure,
// the deadline or too much output is no answer.
func (s *Opener) probe(ctx context.Context, argv ...string) string {
	r, err := s.o.Run(ctx, subprocess.Spec{Argv: argv, Env: s.env,
		Launch: sandbox.Trusted("a fixed query of the system for an installed application")},
		subprocess.RunOptions{Timeout: s.o.Config.ProbeTimeout, MaxOutput: probeOutput})
	if err != nil {
		s.o.Log("host/openpath: %s: %v", filepath.Base(argv[0]), err)
		return ""
	}
	if r.ExitCode != 0 {
		return ""
	}
	return string(r.Stdout.Bytes)
}

// appPath is the program registered for exe under the user's or the machine's
// App Paths, read with the system's own registry reader.
func (s *Opener) appPath(ctx context.Context, exe string) string {
	reg := filepath.Join(s.env.Get("SYSTEMROOT"), "System32", "reg.exe")
	if !filepath.IsAbs(reg) {
		return ""
	}
	for _, hive := range []string{"HKCU", "HKLM"} {
		out := s.probe(ctx, reg, "query", hive+`\Software\Microsoft\Windows\CurrentVersion\App Paths\`+exe, "/ve")
		for line := range strings.Lines(out) {
			_, v, ok := strings.Cut(line, "REG_SZ")
			if p := strings.Trim(strings.TrimSpace(v), `"`); ok && filepath.IsAbs(p) && strings.EqualFold(filepath.Base(p), exe) && isProgram(p) {
				return p
			}
		}
	}
	return ""
}

// desktop is the command of the desktop entry id, its program resolved: a
// wrapper (flatpak run, env) opens nothing without the entry's own arguments.
func (s *Opener) desktop(id string) []string {
	dirs := []string{s.env.Get("XDG_DATA_HOME")}
	if dirs[0] == "" {
		dirs[0] = filepath.Join(s.env.Get("HOME"), ".local", "share")
	}
	system := s.env.Get("XDG_DATA_DIRS")
	if system == "" {
		system = "/usr/local/share:/usr/share"
	}
	for _, d := range append(dirs, filepath.SplitList(system)...) {
		if !filepath.IsAbs(d) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(d, "applications", id+".desktop"))
		if err != nil {
			continue
		}
		_, main, _ := strings.Cut(string(b), "[Desktop Entry]")
		main, _, _ = strings.Cut(main, "\n[")
		for line := range strings.Lines(main) {
			v, ok := strings.CutPrefix(line, "Exec=")
			if !ok {
				continue
			}
			argv := execArgs(v)
			if argv == nil {
				continue
			}
			if p, err := subprocess.Lookup(argv[0], s.env); err == nil && isProgram(p) {
				argv[0] = p
				return argv
			}
		}
	}
	return nil
}

// execEscapes are the escapes of a desktop entry's string value, which are
// undone before the quoting of Exec is read.
var execEscapes = strings.NewReplacer(`\\`, `\`, `\s`, " ", `\n`, "\n", `\t`, "\t", `\r`, "\r")

// execArgs is the fixed arguments of an Exec value, program first: without the
// field codes and the @@ and @@u Flatpak puts around them. It is nil when a
// quote is left open, or when a field code is only part of an argument, which
// would be wrong without its value.
func execArgs(v string) []string {
	var argv []string
	for _, w := range splitExec(execEscapes.Replace(strings.TrimSpace(v))) {
		if w == "@@" || w == "@@u" || len(w) == 2 && w[0] == '%' && strings.Contains("fFuUdDnNickvm", w[1:]) {
			continue
		}
		if strings.Contains(strings.ReplaceAll(w, "%%", ""), "%") {
			return nil
		}
		argv = append(argv, strings.ReplaceAll(w, "%%", "%"))
	}
	return argv
}

// splitExec splits v at the blanks outside quotes; nil when a quote is left
// open. Single quotes and a backslash outside quotes are not in the
// specification, but desktops read them as a shell does, so entries use them.
func splitExec(v string) []string {
	var words []string
	var word []byte
	var quote byte
	open := false
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case quote == 0 && (c == ' ' || c == '\t' || c == '\n' || c == '\r'):
			if open {
				words, word, open = append(words, string(word)), nil, false
			}
			continue
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case quote != 0 && c == quote:
			quote = 0
		case c == '\\' && i+1 < len(v) && (quote == 0 || quote == '"' && strings.IndexByte("\"`$\\", v[i+1]) >= 0):
			i++
			word = append(word, v[i])
		default:
			word = append(word, c)
		}
		open = true
	}
	if quote != 0 {
		return nil
	}
	if open {
		words = append(words, string(word))
	}
	return words
}

// bundle is the application bundle of e: in its usual places, else the first
// one Spotlight names whose Info.plist holds the same identifier.
func (s *Opener) bundle(ctx context.Context, e Entry) string {
	for _, b := range e.Bundles {
		if p, ok := s.expand(b); ok && s.bundleID(ctx, p) == e.Bundle {
			return p
		}
	}
	for line := range strings.Lines(s.probe(ctx, "/usr/bin/mdfind", "kMDItemCFBundleIdentifier == '"+e.Bundle+"'")) {
		if p := strings.TrimSpace(line); filepath.IsAbs(p) && filepath.Ext(p) == ".app" && s.bundleID(ctx, p) == e.Bundle {
			return p
		}
	}
	return ""
}

// bundleID is the identifier in bundle's Info.plist, which may be in the binary
// form, so plutil writes it as XML.
func (s *Opener) bundleID(ctx context.Context, bundle string) string {
	plist := filepath.Join(bundle, "Contents", "Info.plist")
	if _, err := os.Stat(plist); err != nil {
		return ""
	}
	d := xml.NewDecoder(strings.NewReader(s.probe(ctx, "/usr/bin/plutil", "-convert", "xml1", "-o", "-", plist)))
	key := ""
	for {
		t, err := d.Token()
		if err != nil {
			if err != io.EOF {
				s.o.Log("host/openpath: Info.plist of %s: %v", bundle, err)
			}
			return ""
		}
		el, ok := t.(xml.StartElement)
		if !ok || (el.Name.Local != "key" && el.Name.Local != "string") {
			continue
		}
		var v string
		if d.DecodeElement(&v, &el) != nil {
			return ""
		}
		if el.Name.Local == "string" && key == "CFBundleIdentifier" {
			return v
		}
		key = v
	}
}

// Config configures host.openpath.
type Config struct {
	// Enabled turns the feature on; unset is on.
	Enabled *bool `json:"enabled,omitempty"`
	// ProbeTimeout bounds one query of the system for an application.
	ProbeTimeout time.Duration `json:"probeTimeout,omitempty"`
	// LaunchWatch is how long Open waits for an application that fails at once.
	LaunchWatch time.Duration `json:"launchWatch,omitempty"`
	// RefreshAfter is how old the list of found applications may be.
	RefreshAfter time.Duration `json:"refreshAfter,omitempty"`
	// Apps are the operator's own applications.
	Apps []AppConfig `json:"apps,omitempty"`
}

// AppConfig is one operator application.
type AppConfig struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Kind  Kind   `json:"kind,omitempty"`
	// Command is the program, absolute or a name on the PATH, and its
	// arguments; an argument "{path}" is replaced by the directory, which is
	// otherwise the last argument.
	Command []string `json:"command"`
}

func (c Config) enabled() bool { return c.Enabled == nil || *c.Enabled }

func (c Config) withDefaults() Config {
	for _, d := range []struct {
		v   *time.Duration
		def time.Duration
	}{{&c.ProbeTimeout, 10 * time.Second}, {&c.LaunchWatch, time.Second}, {&c.RefreshAfter, time.Minute}} {
		if *d.v <= 0 {
			*d.v = d.def
		}
	}
	return c
}

func (c Config) entries() []Entry {
	var out []Entry
	for _, a := range c.Apps {
		if a.ID == "" || len(a.Command) == 0 {
			continue
		}
		e := Entry{App: App{ID: a.ID, Label: a.Label, Kind: a.Kind}, Args: a.Command[1:]}
		if e.Label == "" {
			e.Label = a.ID
		}
		if e.Kind == "" {
			e.Kind = Editor
		}
		if filepath.IsAbs(a.Command[0]) {
			e.Files = a.Command[:1]
		} else {
			e.Commands = a.Command[:1]
		}
		out = append(out, e)
	}
	return out
}
