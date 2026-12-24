package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/sessionshare"
)

// SurfaceFile is the static reader's output (tools/harness-gate/surface.File,
// P-2): archtest.Surface's fields, of which the reader leaves Packages, Routes
// and Access empty, plus the catalogue-name-to-package map and the route
// registrars.
type SurfaceFile struct {
	archtest.Surface
	// Components maps each constant cordis.Define name to the package of that
	// call.
	Components map[string]string
	// Registrars are the packages registering routes, each with the catalogue
	// names whose component reaches the registration.
	Registrars []Registrar
}

// Registrar is a package calling (*web.Routes).Handle (or a ServeMux outside
// host/web) and the catalogue names reaching that call.
type Registrar struct {
	Package string
	Names   []string
}

// Record is one composition of the routes file TestRouteSurface writes: a
// profile whose composition holds no host.web has HostWeb false and no route.
type Record struct {
	Profile string  `json:"profile"`
	HostWeb bool    `json:"hostWeb"`
	Routes  []Route `json:"routes"`
	// Components are the catalogue names the composition holds.
	Components []string `json:"components"`
}

// Route is one (*web.Routes).List() entry with its owner's catalogue name.
type Route struct {
	Component string `json:"component"`
	Method    string `json:"method"`
	Pattern   string `json:"pattern"`
	Name      string `json:"name"`
}

func (r Route) String() string {
	return fmt.Sprintf("route %s %s %s of %q", r.Name, r.Method, r.Pattern, r.Component)
}

// WebProfile is the profile whose record must hold host.web and a route.
const WebProfile = "web"

// AuthPackage is the owner's browser sign-in, whose sign-in routes are not a
// model vendor's.
const AuthPackage = archtest.HarnessModule + "/internal/host/auth"

// AccessRoles are the named session roles the access table is filled from;
// accessTable adds the share viewer's.
var AccessRoles = []string{"reader", "operator", "admin"}

// readSurface merges the reader's surface, the run-time routes, the graph and
// the access table into the surface rules' input. It refuses, naming each
// cause, an input a reader that found nothing could produce: no route in any
// record; a missing, host.web-less or route-less web record; an empty access
// table; a route whose component has no package; a registrar linked into
// cmd/dsh reached by no composed component; a graph without cmd/dsh or with an
// empty closure (P-28). It returns a "not linked" line for each registrar
// outside the cmd/dsh closure of the tag's graph, which it does not check.
func readSurface(surfaceFile, routesFile, tag string, pkgs []archtest.Package) (archtest.Surface, []string, error) {
	var sf SurfaceFile
	if err := decodeStrict(surfaceFile, &sf); err != nil {
		return archtest.Surface{}, nil, err
	}
	var records []Record
	if err := decodeStrict(routesFile, &records); err != nil {
		return archtest.Surface{}, nil, err
	}
	linked, err := linkedInto(DshPackage, pkgs)
	if err != nil {
		return archtest.Surface{}, nil, err
	}
	s := sf.Surface
	s.Packages = pkgs
	s.Routes = nil
	var errs []error
	web := slices.IndexFunc(records, func(r Record) bool { return r.Profile == WebProfile })
	switch {
	case web < 0:
		errs = append(errs, fmt.Errorf("%s: the %s record is missing", routesFile, WebProfile))
	case !records[web].HostWeb:
		errs = append(errs, fmt.Errorf("%s: the %s record has hostWeb false", routesFile, WebProfile))
	case len(records[web].Routes) == 0:
		errs = append(errs, fmt.Errorf("%s: the %s record holds no route", routesFile, WebProfile))
	}
	composed := map[string]bool{}
	total := 0
	for _, rec := range records {
		if !rec.HostWeb && len(rec.Routes) > 0 {
			errs = append(errs, fmt.Errorf("%s: the %s record has hostWeb false and %d routes", routesFile, rec.Profile, len(rec.Routes)))
		}
		for _, name := range rec.Components {
			composed[name] = true
		}
		total += len(rec.Routes)
		for _, r := range rec.Routes {
			pkg, ok := sf.Components[r.Component]
			if !ok || pkg == "" {
				errs = append(errs, fmt.Errorf("%s of profile %s: component %q has no package in %s", r, rec.Profile, r.Component, surfaceFile))
				continue
			}
			s.Routes = append(s.Routes, archtest.Route{Package: pkg, Method: r.Method, Path: r.Pattern})
			s.Registrations = append(s.Registrations, routeRegistrations(pkg, r)...)
		}
	}
	if total == 0 {
		errs = append(errs, fmt.Errorf("%s: the route list is empty: no record holds a route", routesFile))
	}
	var unlinked []string
	for _, reg := range sf.Registrars {
		switch {
		case !linked[reg.Package]:
			unlinked = append(unlinked, fmt.Sprintf("registrar %s: not linked into cmd/dsh (-tags=%s), not checked", reg.Package, tag))
		case !slices.ContainsFunc(reg.Names, func(n string) bool { return composed[n] }):
			errs = append(errs, fmt.Errorf("registrar %s is reached from %q, which no composition in %s holds", reg.Package, reg.Names, routesFile))
		}
	}
	s.Access = accessTable()
	if len(s.Access) == 0 {
		errs = append(errs, errors.New("the access table holds no role"))
	}
	return s, unlinked, errors.Join(errs...)
}

// DshPackage is the release binary; a registrar outside its import closure
// registers no route in a shipped build (P-28).
const DshPackage = archtest.HarnessModule + "/cmd/dsh"

// linkedInto returns the transitive non-test Imports closure of root in pkgs,
// refusing a graph that lacks root or in which root imports nothing, so a wrong
// graph cannot pass by excluding every registrar.
func linkedInto(root string, pkgs []archtest.Package) (map[string]bool, error) {
	imports := make(map[string][]string, len(pkgs))
	for _, p := range pkgs {
		imports[p.ImportPath] = p.Imports
	}
	if _, ok := imports[root]; !ok {
		return nil, fmt.Errorf("the graph lists no %s (cmd/dsh), so no registrar can be attributed to the release binary", root)
	}
	linked := map[string]bool{}
	queue := slices.Clone(imports[root])
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if p == root || linked[p] {
			continue
		}
		linked[p] = true
		queue = append(queue, imports[p]...)
	}
	if len(linked) == 0 {
		return nil, fmt.Errorf("the import closure of %s (cmd/dsh) is empty", root)
	}
	return linked, nil
}

// routeRegistrations derives rule 9's registrations from a route: a callback
// route (a "callback" pattern segment) and, outside host/auth, a sign-in
// component (a "signin" or "login" pattern segment).
func routeRegistrations(pkg string, r Route) []archtest.Registration {
	var out []archtest.Registration
	if hasSegment(r.Pattern, "callback") {
		out = append(out, archtest.Registration{Package: pkg, Kind: archtest.CallbackRoute, Name: r.Name, Path: r.Pattern})
	}
	if !strings.HasPrefix(pkg+"/", AuthPackage+"/") && (hasSegment(r.Pattern, "signin") || hasSegment(r.Pattern, "login")) {
		out = append(out, archtest.Registration{Package: pkg, Kind: archtest.SignInComponent, Name: r.Component, Path: r.Pattern})
	}
	return out
}

// hasSegment reports whether a path segment of pattern, or a dot-, dash- or
// underscore-separated part of one, is word (case-insensitively).
func hasSegment(pattern, word string) bool {
	for _, seg := range strings.Split(pattern, "/") {
		for _, part := range strings.FieldsFunc(seg, func(r rune) bool { return r == '.' || r == '-' || r == '_' }) {
			if strings.EqualFold(part, word) {
				return true
			}
		}
	}
	return false
}

// accessTable is the run-time access table: each named role's actions, and the
// share viewer's (rule 6), read from the role its policy binds.
func accessTable() map[string][]string {
	table := map[string][]string{}
	for _, name := range AccessRoles {
		if role, ok := access.SessionRole(name); ok {
			table[name] = role.Actions
		}
	}
	viewer := sessionshare.ViewerRole()
	table[viewer.Name] = viewer.Actions
	return table
}

// decodeStrict decodes the one JSON value of file into v, refusing unknown
// fields and trailing data.
func decodeStrict(file string, v any) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("%s: data after the JSON value", file)
	}
	return nil
}
