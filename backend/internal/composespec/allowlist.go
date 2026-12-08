package composespec

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"gopkg.in/yaml.v3"
)

// RuleUnreviewedKey: a key Toft hasn't reviewed (of class grant or never in
// keyTable, or with no row). Report-only for now
// (private/plans/2026-12-02-compose-allowlist.md section 6): Unreviewed
// finds them and the deploy policy logs them as warnings; it joins ruleInfos
// when it can refuse.
const RuleUnreviewedKey Rule = "unreviewed_key"

// keyClass is what Toft makes of a key path in a compose file.
type keyClass int

const (
	// classOpen: anyone may use it, and each key below it has a row.
	classOpen keyClass = iota + 1
	// classFree: anyone may use it, and what is below it is the author's
	// (a map whose keys they name) or a named rule's to read; nothing below
	// it is looked up.
	classFree
	// classRuled: one of the named rules owns it and everything below it.
	classRuled
	// classGrant: refused unless an operator allows it, with its value, for
	// the project.
	classGrant
	// classNever: refused, and no grant.
	classNever
)

// Unreviewed loads src and returns a violation for every key in it that Toft
// hasn't reviewed, as either walk finds it: the raw walk over the YAML of
// every file Compose reads, and the loaded walk over compose-go's project;
// and for every value outside its key's reviewed set (unreviewedValues). A
// file that doesn't load gives none: the policy refuses it already.
//
// ponytail: loads the file a second time beside InspectLimits; fold it in
// when the allowlist enforces (the plan's step 7).
func Unreviewed(ctx context.Context, src Source) []Violation {
	src.Overrides = nil // the platform's own files
	project, vs, err := Load(ctx, src)
	if err != nil || project == nil || len(vs) > 0 {
		return nil
	}
	f := &findings{seen: map[string]bool{}, files: map[string]string{}}
	walkRaw(src, func(pattern, file, field string, c keyClass, value func() any) {
		// A grant is made from the value Docker runs, which the loaded walk
		// finds (an extends base's key in the service that extends it, merged;
		// a zero value runs nothing): the raw walk only says which file it is
		// in. A key compose-go has no field for is pinned by its YAML.
		if c == classGrant && !noLoadedField[pattern] {
			if file != "" {
				f.files[field] = file
			}
			return
		}
		f.add(pattern, file, field, c, value)
	})
	relativeWatchPaths(project)
	walkLoaded(project, f.add)
	return append(f.vs, unreviewedValues(project, src.AppNetworks.Isolated)...)
}

// relativeWatchPaths makes develop.watch paths, which compose-go makes
// absolute with symlinks resolved, relative to the stack's directory: a
// grant pins develop's value, and each deploy checks out to a new directory.
func relativeWatchPaths(p *types.Project) {
	dir, err := filepath.EvalSymlinks(p.WorkingDir)
	if err != nil {
		dir = p.WorkingDir
	}
	for _, services := range []types.Services{p.Services, p.DisabledServices} {
		for _, s := range services {
			if s.Develop == nil {
				continue
			}
			for i, w := range s.Develop.Watch {
				if rel, err := filepath.Rel(dir, w.Path); err == nil {
					s.Develop.Watch[i].Path = rel
				}
			}
		}
	}
}

// noLoadedField are the grant keys compose-go v2.15.0's model has no field
// for.
var noLoadedField = map[string]bool{"services.*.pull_refresh_after": true}

type findings struct {
	vs   []Violation
	seen map[string]bool
	// files are the files the raw walk found grant keys in, by field.
	files map[string]string
}

// add records a finding for a key of class c, once per field. file is the
// file it is in when that isn't the stack's own; pattern "" is a file or a
// reference the raw walk couldn't read. A grant key's finding carries its row
// and its value as canonical JSON, which a grant pins, unless the value holds
// ${...}: as a build field's, something after this check could evaluate it
// (a key pinned by its YAML is read before interpolation).
func (f *findings) add(pattern, file, field string, c keyClass, value func() any) {
	if c == classOpen || c == classFree || c == classRuled || f.seen[field] {
		return
	}
	f.seen[field] = true
	v := Violation{Rule: RuleUnreviewedKey, Service: serviceOf(pattern, field), Field: field}
	if c == classGrant {
		if b, err := json.Marshal(value()); err == nil && !strings.Contains(string(b), "${") {
			v.Key, v.Value = pattern, string(b)
		}
	}
	if file == "" {
		file = f.files[field]
	}
	switch {
	case pattern == "":
		v.Message = "Toft couldn't read this the way Compose does, so it couldn't check its keys"
	case c == classNever:
		v.Message = "Toft doesn't run this key. Remove it"
	case c == classGrant && v.Key == "":
		v.Message = "Toft doesn't run this key yet, and an operator can't allow a value that holds ${...}. Remove it, or write the value out"
	default:
		v.Message = "Toft doesn't run this key yet. Remove it, or ask an operator of this instance to allow it for this project"
	}
	if file != "" {
		v.Message += " (in " + file + ")"
	}
	f.vs = append(f.vs, v)
}

// serviceOf is the compose service a field is in, when it is in one.
func serviceOf(pattern, field string) string {
	if !strings.HasPrefix(pattern, "services.*") {
		return ""
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(field, "services."), ".")
	return name
}

// child returns the row of key k below the row parent ("" for the top
// level): its own, else the parent's author-named one (parent.*), with its
// class, or 0 when there is neither.
func child(parent, k string) (string, keyClass) {
	for _, p := range []string{join(parent, k), join(parent, "*")} {
		if c, ok := keyTable[p]; ok {
			return p, c
		}
	}
	return join(parent, k), 0
}

func join(parent, k string) string {
	if parent == "" {
		return k
	}
	return parent + "." + k
}

// emitFunc is told every key a walk looks up: its row (or where it would
// be), the file it is in (raw walk, other files only), the field as the
// author wrote it, its class (0: no row), and its value (nil with no row).
type emitFunc func(pattern, file, field string, c keyClass, value func() any)

// maxRawVisits bounds the raw walk, as compose-go bounds its own
// (defaultMaxNodeVisits): an alias repeated inside aliases multiplies, and a
// file compose-go never parsed may hold a cycle.
const maxRawVisits = 100_000

// walkRaw reads every file Compose reads for src as YAML and looks up every
// mapping key at every depth: the stack's own file (or inline content), each
// file an include names, and the service each extends names. It reads key
// names, and the include and extends paths, nothing else. A file it can't
// read or follow is a finding of its own.
//
// ponytail: compose-go v2.15.0 doesn't report the files it reads for a
// nested include or extends (its listeners skip them), so they are followed
// here, by the rules the sandbox holds them to: relative, no "..", inside
// Root, from the working folder of the file that names them (the project
// folder for the stack's own file; an include's first path's folder for each
// of its files; an extends base's own folder). A path with ${…} in it isn't
// resolved: it is a finding. Use compose-go's list if a later version
// reports every file.
func walkRaw(src Source, emit emitFunc) {
	root := filepath.Clean(src.Root)
	projectDir := root
	if src.ProjectDir != "" {
		projectDir = filepath.Clean(src.ProjectDir)
		if !filepath.IsAbs(projectDir) {
			projectDir = filepath.Join(root, projectDir)
		}
	}
	w := &rawWalker{root: root, emit: emit, done: map[string]bool{}, docs: map[string][]*yaml.Node{}}
	// Files are read through root, so a symlink can't lead out of it.
	if r, err := os.OpenRoot(root); err == nil {
		w.fsys = r
		defer func() { _ = r.Close() }()
	}
	if src.File == "" {
		docs, err := decodeAll([]byte(src.Content))
		if err != nil {
			emit("", "", fileField(""), 0, nil)
		}
		w.walk(rawRef{dir: projectDir}, "", docs)
	} else {
		w.own = filepath.Join(root, src.File)
		w.queue = []rawRef{{path: w.own, dir: projectDir}}
	}
	for len(w.queue) > 0 {
		next := w.queue[0]
		w.queue = w.queue[1:]
		w.read(next)
	}
}

type rawWalker struct {
	root, own string
	emit      emitFunc
	fsys      *os.Root
	visits    int
	done      map[string]bool
	docs      map[string][]*yaml.Node
	queue     []rawRef
	// cur is the file being walked, name its field ("" for the stack's own).
	cur  rawRef
	name string
}

// rawRef is a file to walk, from the working folder compose-go reads it
// with: all of it, or (an extends base) one service.
type rawRef struct {
	path, service, dir string
}

func (w *rawWalker) read(r rawRef) {
	key := r.path + "\x00" + r.service + "\x00" + r.dir
	if w.done[key] {
		return
	}
	w.done[key] = true
	name := ""
	if r.path != w.own {
		name = relField(w.root, r.path)
	}
	docs, ok := w.docs[r.path]
	if !ok {
		var content []byte
		rel, err := filepath.Rel(w.root, r.path)
		if err == nil && w.fsys == nil {
			err = os.ErrNotExist
		}
		if err == nil {
			content, err = w.fsys.ReadFile(rel)
		}
		if err == nil {
			docs, err = decodeAll(content)
		}
		if err != nil {
			w.emit("", "", fileField(name), 0, nil)
		}
		w.docs[r.path] = docs
	}
	w.walk(r, name, docs)
}

// decodeAll decodes every document of a file, as far as it reads.
func decodeAll(content []byte) ([]*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(content))
	var docs []*yaml.Node
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				return docs, nil
			}
			return docs, err
		}
		docs = append(docs, &doc)
	}
}

func (w *rawWalker) walk(r rawRef, name string, docs []*yaml.Node) {
	w.cur, w.name = r, name
	for _, doc := range docs {
		if r.service == "" {
			w.node(doc, "", "")
		} else if n := w.lookup(w.lookup(doc, "services"), r.service); n != nil {
			w.node(n, "services.*", "services."+r.service)
		}
	}
}

func fileField(name string) string {
	if name == "" {
		return "the compose file"
	}
	return name
}

// spend counts one step of the walk, and is false once the walk is past its
// bound (a finding, once).
func (w *rawWalker) spend() bool {
	w.visits++
	if w.visits == maxRawVisits+1 {
		w.emit("", "", fileField(w.name), 0, nil)
	}
	return w.visits <= maxRawVisits
}

// ref queues a file the walked one names. first is the first path of the
// include it is in, whose folder compose-go reads all of them from. An
// extends with no file names a service of the walked file: walked already,
// unless only one service of that file is.
func (w *rawWalker) ref(path, service, first string) {
	if path == "" {
		if w.cur.service != "" {
			w.queue = append(w.queue, rawRef{path: w.cur.path, service: service, dir: w.cur.dir})
		}
		return
	}
	p := filepath.Join(w.cur.dir, path)
	if strings.Contains(path, "$") || filepath.IsAbs(path) || hasDotDot(path) || !Within(w.root, p) {
		w.emit("", w.name, path, 0, nil)
		return
	}
	dir := filepath.Dir(p)
	if first != "" {
		dir = filepath.Dir(filepath.Join(w.cur.dir, first))
	}
	w.queue = append(w.queue, rawRef{path: p, service: service, dir: dir})
}

// node looks up every mapping key under n, which sits at row pattern and
// field. Aliases are followed and merge keys (<<) put their keys at n's
// level, as YAML reads them.
func (w *rawWalker) node(n *yaml.Node, pattern, field string) {
	if n == nil || !w.spend() {
		return
	}
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			w.node(c, pattern, field)
		}
	case yaml.AliasNode:
		w.node(n.Alias, pattern, field)
	case yaml.SequenceNode:
		p := join(pattern, "[]")
		for i, item := range n.Content {
			if s := scalar(item); p == "include.[]" && s != "" {
				w.ref(s, "", "")
			}
			w.node(item, p, fmt.Sprintf("%s[%d]", field, i))
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.ShortTag() == "!!merge" {
				w.merge(v, pattern, field)
				continue
			}
			p, c := child(pattern, k.Value)
			// An extension, where the key isn't one the author names (a
			// service called x-web is a service).
			if c == 0 && strings.HasPrefix(k.Value, "x-") {
				continue
			}
			f := join(field, k.Value)
			w.emit(p, w.name, f, c, func() any {
				var x any
				_ = v.Decode(&x)
				return x
			})
			if c != classOpen {
				continue
			}
			switch p {
			case "include.[].path":
				w.includePaths(v)
			case "services.*.extends":
				if s := scalar(v); s != "" {
					w.ref("", s, "")
				} else {
					w.ref(scalar(w.lookup(v, "file")), scalar(w.lookup(v, "service")), "")
				}
			}
			w.node(v, p, f)
		}
	}
}

func (w *rawWalker) merge(v *yaml.Node, pattern, field string) {
	if v = deref(v); v == nil || !w.spend() {
		return
	}
	if v.Kind == yaml.SequenceNode {
		for _, item := range v.Content {
			w.merge(item, pattern, field)
		}
		return
	}
	w.node(v, pattern, field)
}

// includePaths queues the files an include's long form names: a path, or a
// list of them read from the first one's folder.
func (w *rawWalker) includePaths(n *yaml.Node) {
	if s := scalar(n); s != "" {
		w.ref(s, "", "")
		return
	}
	n = deref(n)
	if n == nil || n.Kind != yaml.SequenceNode {
		return
	}
	first := ""
	for _, item := range n.Content {
		if s := scalar(item); s != "" {
			if first == "" {
				first = s
			}
			w.ref(s, "", first)
		}
	}
}

func deref(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

func scalar(n *yaml.Node) string {
	n = deref(n)
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

// lookup returns the value of key in the mapping n (a document's root, an
// alias's target; a key of n's own wins over a merged one), or nil.
func (w *rawWalker) lookup(n *yaml.Node, key string) *yaml.Node {
	if n = deref(n); n == nil || !w.spend() {
		return nil
	}
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = deref(n.Content[0])
	}
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	var merged []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.ShortTag() == "!!merge" {
			merged = append(merged, v)
		} else if k.Value == key {
			return deref(v)
		}
	}
	for _, m := range merged {
		m = deref(m)
		items := []*yaml.Node{m}
		if m != nil && m.Kind == yaml.SequenceNode {
			items = m.Content
		}
		for _, item := range items {
			if v := w.lookup(item, key); v != nil {
				return v
			}
		}
	}
	return nil
}

// walkLoaded looks up every field compose-go's project sets, by its YAML
// name, services of inactive profiles included.
func walkLoaded(p *types.Project, emit emitFunc) {
	walkValue(reflect.ValueOf(*p), "", "", emit)
	walkValue(reflect.ValueOf(p.DisabledServices), "services", "services", emit)
}

func walkValue(v reflect.Value, pattern, field string, emit emitFunc) {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			if name := yamlName(t.Field(i)); name != "" && !v.Field(i).IsZero() {
				walkKey(v.Field(i), pattern, field, name, emit)
			}
		}
	case reflect.Map:
		keys := v.MapKeys()
		sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
		for _, k := range keys {
			walkKey(v.MapIndex(k), pattern, field, k.String(), emit)
		}
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return
		}
		for i := 0; i < v.Len(); i++ {
			walkValue(v.Index(i), join(pattern, "[]"), fmt.Sprintf("%s[%d]", field, i), emit)
		}
	}
}

func walkKey(v reflect.Value, pattern, field, k string, emit emitFunc) {
	p, c := child(pattern, k)
	f := join(field, k)
	emit(p, "", f, c, v.Interface)
	if c == classOpen {
		walkValue(v, p, f, emit)
	}
}

// yamlName is a struct field's key in a compose file, or "" for one that
// isn't a key (yaml:"-", the inline extensions).
func yamlName(f reflect.StructField) string {
	if !f.IsExported() {
		return ""
	}
	name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
	if name == "" || name == "-" || strings.HasPrefix(name, "#") {
		return ""
	}
	return name
}

// GrantKey reports whether key is a row of the allowlist an operator can
// allow for a project (services.*.dns).
func GrantKey(key string) bool { return keyTable[key] == classGrant }

// valuesRevision is unreviewedValues' revision: bump it with any change to
// what that function accepts, so AllowlistVersion changes with it.
const valuesRevision = "1"

// AllowlistVersion identifies what Unreviewed finds: a hash of keyTable and
// valuesRevision. A check recorded under another version is out of date.
func AllowlistVersion() string {
	keys := make([]string, 0, len(keyTable))
	for k := range keyTable {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	fmt.Fprintf(h, "values %s\n", valuesRevision)
	for _, k := range keys {
		fmt.Fprintf(h, "%s %d\n", k, keyTable[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}
