package main

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A translation sheet is one language's strings from both apps as a CSV file,
// for drafting and review in any spreadsheet: one row for each string, or for
// each form of a plural, with what a translator needs beside it. A string
// both apps say alike in English, and translate alike, is one row.
var sheetColumns = []string{
	"android", "ios", "form", "screen", "english", "note", "placeholders", "glossary", "onebusaway", "current", "translation",
}

// A sheetRow is one row of a sheet.
type sheetRow struct {
	// android is the Android string's name and ios the iOS string's XLIFF
	// unit; a row for both apps has both. form is a plural's category, ""
	// for a string with no plural.
	android, ios, form string
	// What a translator reads: the screen it is on, from the Android name, the
	// English, its note, its placeholders, the glossary's words for the terms
	// it uses, and what other OneBusAway apps say.
	screen, english, note, placeholders, glossary, onebusaway string
	// current is the translation the apps have now; translation is for a
	// new or corrected one.
	current, translation string
	line                 int // its line in a sheet read back
}

// byteOrderMark starts a sheet: the export writes one, and a spreadsheet
// saving "CSV UTF-8" does too.
const byteOrderMark = "\ufeff"

func (r sheetRow) fields() []string {
	return []string{r.android, r.ios, r.form, r.screen, r.english, r.note, r.placeholders, r.glossary, r.onebusaway, r.current, r.translation}
}

// A project is one language's strings in both apps: the English and the
// language's Android strings, and the iOS strings in the XLIFF Xcode
// exported for the language, which is nil without one.
type project struct {
	root, lang string
	english    []androidString
	byName     map[string]androidString
	current    map[string]*version // the language's Android strings, by name
	xliff      *xliffDoc
	byID       map[string]*xliffUnit
	glossary   []term
}

func loadProject(root, lang, xliffPath string) (*project, error) {
	dir := valuesDirFor(lang)
	if dir == "" {
		return nil, fmt.Errorf("%q is not a language tag such as hi, pt-BR or zh-Hans", lang)
	}
	res := filepath.Join(root, androidRes)
	english, err := readStringsXML(root, filepath.Join(res, "values", "strings.xml"))
	if err != nil {
		return nil, err
	}
	p := &project{root: root, lang: lang, english: english, byName: map[string]androidString{}, current: map[string]*version{}, byID: map[string]*xliffUnit{}}
	for _, s := range english {
		p.byName[s.key] = s
	}
	translated, err := readStringsXML(root, filepath.Join(res, dir, "strings.xml"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, s := range translated {
		p.current[s.key] = s.version
	}
	if xliffPath != "" {
		if p.xliff, err = readXLIFF(xliffFile(xliffPath, lang)); err != nil {
			return nil, err
		}
		p.xliff.units = slices.DeleteFunc(p.xliff.units, isWidgetName)
		for _, u := range p.xliff.units {
			if _, dup := p.byID[u.id]; dup {
				return nil, fmt.Errorf("%s: two strings have the id %q", p.xliff.path, u.id)
			}
			p.byID[u.id] = u
		}
	}
	if p.glossary, err = readGlossary(root); err != nil {
		return nil, err
	}
	return p, nil
}

// isWidgetName is true for the widget extension's two names, which Xcode
// exports from its WidgetsInfo.plist with the same ids as the app's own. They
// are left out of the sheet, and the import leaves them as Xcode wrote them:
// nobody sees the extension's names, and with them in, two strings would have
// one id.
func isWidgetName(u *xliffUnit) bool {
	return filepath.Base(u.file) == "WidgetsInfoPlist.strings" && (u.id == "CFBundleDisplayName" || u.id == "CFBundleName")
}

// An iosString is the XLIFF units of one iOS string, in file order: one for a
// plain string, one for each form of one with variations.
type iosString struct {
	key   string
	units []*xliffUnit
}

func (p *project) iosStrings() []*iosString {
	if p.xliff == nil {
		return nil
	}
	var out []*iosString
	byKey := map[string]*iosString{}
	for _, u := range p.xliff.units {
		k := u.file + "\x00" + u.key()
		s, ok := byKey[k]
		if !ok {
			s = &iosString{key: u.key()}
			byKey[k] = s
			out = append(out, s)
		}
		s.units = append(s.units, u)
	}
	return out
}

// androidPaths are the forms of s a translation has: the string itself, or
// each plural category the language needs.
func (p *project) androidPaths(s androidString) []string {
	if _, ok := s.version.forms[""]; ok {
		return []string{""}
	}
	var out []string
	for _, c := range pluralCategories(p.lang) {
		out = append(out, "plural."+c)
	}
	return out
}

func englishOf(s androidString, path string) string {
	f, _ := (&unit{app: android, source: s.version}).counterpart(path)
	return f.value
}

// shared pairs each Android string with the iOS string that says the same in
// English, with values of the same types, when only one Android string says
// it and the two apps translate it alike, or neither does: one row then
// writes both apps, and a sheet read back unchanged changes neither. A string
// built from a substitution, which Android writes as a whole plural, keeps a
// row of its own.
func (p *project) shared(groups []*iosString) map[string]*iosString {
	saying := map[string][]androidString{}
	for _, s := range p.english {
		k := comparable(android, englishOf(s, "plural.other"))
		if f, ok := s.version.forms[""]; ok {
			k = comparable(android, f.value)
		}
		saying[k] = append(saying[k], s)
	}
	out := map[string]*iosString{}
	for _, is := range groups {
		other := is.units[0]
		for _, u := range is.units {
			if u.path() == "plural.other" {
				other = u
			}
		}
		same := saying[comparable(ios, other.source)]
		if len(same) != 1 || !p.agree(same[0], is) {
			continue
		}
		out[same[0].key] = is
	}
	return out
}

// agree reports whether every form of is that the Android string's rows
// carry matches the Android string's, in English and in the language. A
// plural form the language's rules don't list, such as a zero variation, has
// a row of its own and doesn't count.
func (p *project) agree(s androidString, is *iosString) bool {
	_, plain := s.version.forms[""]
	paths := p.androidPaths(s)
	for _, u := range is.units {
		path := u.path()
		if (plain && path != "") || (!plain && !strings.HasPrefix(path, "plural.")) {
			return false
		}
		if !slices.Contains(paths, path) {
			continue
		}
		english := englishOf(s, path)
		if comparable(android, english) != comparable(ios, u.source) || !sameTypes(placeholders(android, english), placeholders(ios, u.source)) {
			return false
		}
		var translated *string
		if v, ok := p.current[s.key]; ok {
			if f, ok := v.forms[path]; ok {
				translated = &f.value
			}
		}
		switch {
		case translated == nil && u.target == nil:
		case translated != nil && u.target != nil && toIOS(*translated, u.source) == *u.target:
		default:
			return false
		}
	}
	return true
}

func sameTypes(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// toIOS writes text, a translation in Android's placeholders, with the iOS
// English's: each value's placeholder becomes the iOS English's for the same
// value, numbered when the iOS English numbers its own or the translation
// takes them in another order.
func toIOS(text, iosEnglish string) string {
	specs := map[int]string{}
	numbered := false
	next := 1
	for _, m := range iosPlaceholder.FindAllStringSubmatch(iosEnglish, -1) {
		if placeholderType(m[len(m)-1]) == "" {
			continue
		}
		arg, spec := next, m[0]
		if m[1] != "" {
			arg, _ = strconv.Atoi(m[1])
			spec = "%" + strings.TrimPrefix(spec, "%"+m[1]+"$")
			numbered = true
		} else {
			next++
		}
		specs[arg] = spec
	}
	var args []int
	for _, p := range placeholders(android, text) {
		n, _ := strconv.Atoi(strings.Split(p, ":")[0])
		args = append(args, n)
	}
	for i, n := range args {
		if n != i+1 {
			numbered = true
		}
	}
	next = 1
	return androidPlaceholder.ReplaceAllStringFunc(text, func(ph string) string {
		m := androidPlaceholder.FindStringSubmatch(ph)
		if placeholderType(m[len(m)-1]) == "" {
			return ph
		}
		arg := next
		if m[1] != "" {
			arg, _ = strconv.Atoi(m[1])
		} else {
			next++
		}
		spec, ok := specs[arg]
		if !ok {
			return ph
		}
		if numbered {
			return "%" + strconv.Itoa(arg) + "$" + strings.TrimPrefix(spec, "%")
		}
		return spec
	})
}

// formName is a form's path as a sheet's form column says it: "one" for a
// plural's, "reports: one" for a substitution's.
func formName(path string) string {
	if name, form, ok := strings.Cut(strings.TrimPrefix(path, "@"), "/"); ok && strings.HasPrefix(path, "@") {
		return name + ": " + strings.TrimPrefix(form, "plural.")
	}
	return strings.TrimPrefix(path, "plural.")
}

// screenOf is the screen an Android string is on, which its name starts with.
func screenOf(name string) string {
	screen, _, _ := strings.Cut(name, "_")
	return screen
}

// glossaryNotes is what the glossary says of the terms english uses, for a
// translation into lang.
func glossaryNotes(glossary []term, lang, english string) string {
	var notes []string
	for _, t := range glossary {
		if !t.inEnglish.MatchString(english) {
			continue
		}
		note := t.term
		if t.keep {
			notes = append(notes, note+": keep as it is")
			continue
		}
		var says []string
		if w := t.words[lang]; w != "" {
			says = append(says, w)
		}
		if f := t.forbidden[lang]; len(f) > 0 {
			says = append(says, "not "+strings.Join(f, ", "))
		}
		if len(says) > 0 {
			note += ": " + strings.Join(says, ", ")
		}
		notes = append(notes, note)
	}
	return strings.Join(notes, "; ")
}

func (p *project) describe(r *sheetRow, format, path string, matches matchIndex) {
	if ps := placeholders(format, r.english); len(ps) > 0 {
		r.placeholders = describe(ps)
	}
	r.glossary = glossaryNotes(p.glossary, p.lang, r.english)
	r.onebusaway = matches.lookup(path, format, r.english)
}

// rows is the language's sheet: the Android strings in their file's order,
// each with the iOS string it shares a row with and a row for each of that
// string's forms Android has no row for, then the iOS strings of their own.
func (p *project) rows(matches matchIndex) []sheetRow {
	groups := p.iosStrings()
	shared := p.shared(groups)
	withAndroid := map[*iosString]bool{}
	for _, is := range shared {
		withAndroid[is] = true
	}
	var rows []sheetRow
	for _, s := range p.english {
		is := shared[s.key]
		paths := p.androidPaths(s)
		for _, path := range paths {
			r := sheetRow{android: s.key, form: formName(path), screen: screenOf(s.key), english: englishOf(s, path), note: s.note}
			if v, ok := p.current[s.key]; ok {
				r.current = v.forms[path].value
			}
			if is != nil {
				for _, u := range is.units {
					if u.path() == path {
						r.ios = u.id
					}
				}
			}
			p.describe(&r, android, path, matches)
			rows = append(rows, r)
		}
		if is != nil {
			for _, u := range is.units {
				if !slices.Contains(paths, u.path()) {
					rows = append(rows, p.iosRow(u, matches))
				}
			}
		}
	}
	for _, is := range groups {
		if withAndroid[is] {
			continue
		}
		for _, u := range is.units {
			rows = append(rows, p.iosRow(u, matches))
		}
	}
	return rows
}

// iosRow is the row of an iOS string's form that reaches iOS alone.
func (p *project) iosRow(u *xliffUnit, matches matchIndex) sheetRow {
	r := sheetRow{ios: u.id, form: formName(u.path()), english: u.source, note: u.note, current: u.current()}
	p.describe(&r, ios, u.path(), matches)
	return r
}

// writeSheet writes rows as a sheet. It starts with a byte order mark, so
// that Excel reads the file as UTF-8 rather than in the system's legacy
// encoding.
func writeSheet(w io.Writer, rows []sheetRow) error {
	if _, err := io.WriteString(w, byteOrderMark); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	if err := cw.Write(sheetColumns); err != nil {
		return err
	}
	for _, r := range rows {
		if err := cw.Write(r.fields()); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// readSheet reads a sheet back, by its header's column names, so a
// spreadsheet that moved or added columns still reads.
func readSheet(path string) ([]sheetRow, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cr := csv.NewReader(f)
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	col := map[string]int{}
	for i, name := range header {
		col[strings.TrimSpace(strings.TrimPrefix(name, byteOrderMark))] = i
	}
	for _, name := range []string{"android", "ios", "form", "current", "translation"} {
		if _, ok := col[name]; !ok {
			return nil, fmt.Errorf("%s: no %q column", path, name)
		}
	}
	var rows []sheetRow
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return rows, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		get := func(name string) string {
			if i, ok := col[name]; ok && i < len(rec) {
				return rec[i]
			}
			return ""
		}
		line, _ := cr.FieldPos(0)
		rows = append(rows, sheetRow{
			android: strings.TrimSpace(get("android")), ios: get("ios"), form: strings.TrimSpace(get("form")),
			english: get("english"), current: get("current"), translation: get("translation"), line: line,
		})
	}
}

// exportSheet writes the language's sheet to out, and to warn each file under
// matchesDir it skipped.
func exportSheet(root, xliffPath, matchesDir, lang string, out, warn io.Writer) error {
	p, err := loadProject(root, lang, xliffPath)
	if err != nil {
		return err
	}
	matches := matchIndex{}
	if matchesDir != "" {
		if matches, err = readMatches(matchesDir, lang, warn); err != nil {
			return err
		}
	}
	return writeSheet(out, p.rows(matches))
}

// importSheet writes a sheet's translations into the language's strings.xml
// and its XLIFF, and returns the files it changed. Each row's translation, or
// failing that its current one, goes to the strings it names, with any
// direction control typed as a \u escape read as the character. A sheet whose
// placeholders or plural forms fail the check, or whose text would show a \u
// escape as typed, is refused whole: the findings come back, and nothing is
// written. So is a sheet with two rows for one form of a string, and when one
// of the files can't be written, neither is.
// With draft, the iOS strings the sheet fills in are drafts nobody fluent has
// read, which Xcode then marks machine_translated; without it, they are read.
func importSheet(root, xliffPath, lang, sheetPath string, draft bool) (refused []finding, changed []string, err error) {
	p, err := loadProject(root, lang, xliffPath)
	if err != nil {
		return nil, nil, err
	}
	rows, err := readSheet(sheetPath)
	if err != nil {
		return nil, nil, err
	}
	trans := map[string]map[string]string{}
	for key, v := range p.current {
		trans[key] = map[string]string{}
		for path, f := range v.forms {
			trans[key][path] = f.value
		}
	}
	targets := map[*xliffUnit]string{}
	filled := map[*xliffUnit]bool{} // the iOS units whose row has a translation
	firstLine := map[string]int{}   // by app and key
	rowAt := map[string]int{}       // the line of each form's row, by app, key and form
	twice := func(r sheetRow, key, name string) error {
		if line, ok := rowAt[key]; ok {
			return fmt.Errorf("%s:%d: %s has a row on line %d already: keep one", sheetPath, r.line, name, line)
		}
		rowAt[key] = r.line
		return nil
	}
	for _, r := range rows {
		text := r.translation
		if strings.TrimSpace(text) == "" {
			text = r.current
		}
		text = readTypedControls(text)
		if err := writable(text, r.android != "", r.ios != ""); err != nil {
			return nil, nil, fmt.Errorf("%s:%d: %w", sheetPath, r.line, err)
		}
		if r.android != "" {
			s, ok := p.byName[r.android]
			if !ok {
				return nil, nil, fmt.Errorf("%s:%d: no Android string is named %q", sheetPath, r.line, r.android)
			}
			path, err := p.formPath(s, r.form)
			if err != nil {
				return nil, nil, fmt.Errorf("%s:%d: %s: %w", sheetPath, r.line, r.android, err)
			}
			name := r.android
			if r.form != "" {
				name += " (" + r.form + ")"
			}
			if err := twice(r, android+"\x00"+s.key+"\x00"+path, name); err != nil {
				return nil, nil, err
			}
			if _, seen := firstLine[android+r.android]; !seen {
				firstLine[android+r.android] = r.line
			}
			if text != "" {
				if trans[s.key] == nil {
					trans[s.key] = map[string]string{}
				}
				trans[s.key][path] = text
			}
		}
		if r.ios != "" {
			u, ok := p.byID[r.ios]
			if !ok {
				if p.xliff == nil {
					return nil, nil, fmt.Errorf("%s:%d: an iOS string: give the XLIFF Xcode exported with -xliff", sheetPath, r.line)
				}
				return nil, nil, fmt.Errorf("%s:%d: %s has no string %q", sheetPath, r.line, p.xliff.path, r.ios)
			}
			if err := twice(r, ios+"\x00"+u.id, fmt.Sprintf("iOS's %q", u.id)); err != nil {
				return nil, nil, err
			}
			if _, seen := firstLine[ios+u.file+u.key()]; !seen {
				firstLine[ios+u.file+u.key()] = r.line
			}
			// A row both apps share shows Android's translation as its current
			// text. Left empty, it says nothing new for iOS, whose string may be
			// worded apart since the sheet was written (the check warns where
			// it is): that string stays as it is, text and state (#552).
			fromAndroid := r.android != "" && strings.TrimSpace(r.translation) == ""
			if text != "" && !(fromAndroid && u.target != nil) {
				if r.android != "" {
					text = toIOS(text, u.source)
				}
				targets[u] = text
				filled[u] = strings.TrimSpace(r.translation) != ""
			}
		}
	}

	if refused := p.refusals(trans, targets, sheetPath, firstLine); len(refused) > 0 {
		return refused, nil, nil
	}
	var files []fileWrite
	f, err := p.androidFile(trans)
	if err != nil {
		return nil, nil, err
	}
	if f != nil {
		files = append(files, *f)
	}
	if p.xliff != nil {
		if body := p.xliff.withTargets(targets, filled, draft); string(body) != string(p.xliff.body) {
			files = append(files, fileWrite{path: p.xliff.path, body: body})
		}
	}
	if err := writeFiles(files); err != nil {
		return nil, nil, err
	}
	for _, f := range files {
		changed = append(changed, f.path)
	}
	return nil, changed, nil
}

// writable says why text can't go into strings.xml or the XLIFF as it is: it
// has bytes that are not UTF-8, as a sheet a spreadsheet saved in another
// encoding does, or a character XML can't hold, such as the vertical tab that
// text copied from Word can carry for a line break. nil when it can. android
// and ios say which app's file the row is written to, and the refusal names
// that file: an Android row never reaches the XLIFF, nor an iOS row
// strings.xml.
func writable(text string, android, ios bool) error {
	if !utf8.ValidString(text) {
		return errors.New("the text is not UTF-8: save the sheet as CSV UTF-8")
	}
	file := "strings.xml and the XLIFF"
	switch {
	case android && !ios:
		file = "strings.xml"
	case ios && !android:
		file = "the XLIFF"
	}
	for _, r := range text {
		if !isXMLChar(r) {
			return fmt.Errorf("the text has %U, which %s can't hold", r, file)
		}
	}
	return nil
}

// isXMLChar reports whether XML 1.0 allows r in a document.
func isXMLChar(r rune) bool {
	return r == '\t' || r == '\n' || r == '\r' || r >= 0x20 && r <= 0xd7ff || r >= 0xe000 && r <= 0xfffd || r >= 0x10000 && r <= 0x10ffff
}

// readTypedControls is text with each direction control typed as a \u
// escape read as the character. They can't be seen or typed, so a note asks a
// right-to-left translator for U+2068 and U+2069 around an address written as
// escapes, which would otherwise reach the app as typed. Any other escape
// stays as typed, and the check's escapes rule refuses it.
func readTypedControls(text string) string {
	return unicodeEscape.ReplaceAllStringFunc(text, func(escape string) string {
		code, _ := strconv.ParseUint(escape[2:], 16, 16) // four hex digits, by unicodeEscape
		if r := rune(code); isDirectionControl(r) {
			return string(r)
		}
		return escape
	})
}

// formPath is the form a row's form column names on Android.
func (p *project) formPath(s androidString, form string) (string, error) {
	if _, plain := s.version.forms[""]; plain {
		if form != "" {
			return "", fmt.Errorf("has no plural, but the row's form is %q", form)
		}
		return "", nil
	}
	if !slices.Contains(pluralCategories(p.lang), form) {
		return "", fmt.Errorf("form %q is not one of %s", form, strings.Join(pluralCategories(p.lang), ", "))
	}
	return "plural." + form, nil
}

// refusals is what the check finds wrong with the placeholders, plural forms
// and escapes of the translations about to be written, each at the sheet's
// first row for the string.
func (p *project) refusals(trans map[string]map[string]string, targets map[*xliffUnit]string, sheetPath string, firstLine map[string]int) []finding {
	r := &report{}
	at := func(key string, fallback *version) *version {
		if line, ok := firstLine[key]; ok {
			return &version{file: sheetPath, line: line, forms: map[string]form{}}
		}
		if fallback != nil {
			return &version{file: fallback.file, line: fallback.line, forms: map[string]form{}}
		}
		return &version{file: sheetPath, forms: map[string]form{}}
	}
	for _, s := range p.english {
		forms := trans[s.key]
		if len(forms) == 0 {
			continue
		}
		v := at(android+s.key, p.current[s.key])
		for path, text := range forms {
			v.forms[path] = form{value: text}
		}
		checkTranslation(r, &unit{app: android, key: s.key, note: s.note, source: s.version, trans: map[string]*version{p.lang: v}}, p.lang, p.glossary, "")
	}
	for _, is := range p.iosStrings() {
		source := &version{forms: map[string]form{}}
		v := at(ios+is.units[0].file+is.key, &version{file: relPath(p.root, p.xliff.path)})
		for _, u := range is.units {
			source.forms[u.path()] = form{value: u.source}
			text, ok := targets[u]
			if !ok {
				text = u.current()
			}
			if text != "" {
				v.forms[u.path()] = form{value: text}
			}
		}
		if len(v.forms) > 0 {
			checkTranslation(r, &unit{app: ios, key: is.key, source: source, trans: map[string]*version{p.lang: v}}, p.lang, p.glossary, "")
		}
	}
	var out []finding
	for _, f := range r.findings {
		if f.severity == errorLevel && (f.rule == rulePlaceholders || f.rule == rulePlurals || f.rule == ruleEscapes) {
			out = append(out, f)
		}
	}
	return out
}

// androidFile is the language's strings.xml with trans written in, or nil
// when it would say what it says now, or the language has no Android string
// at all yet. A file there already keeps its comments and layout.
func (p *project) androidFile(trans map[string]map[string]string) (*fileWrite, error) {
	path := filepath.Join(p.root, androidRes, valuesDirFor(p.lang), "strings.xml")
	old, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		for _, forms := range trans {
			if len(forms) > 0 {
				return &fileWrite{path: path, body: stringsXML(p.english, trans, p.lang)}, nil
			}
		}
		return nil, nil
	case err != nil:
		return nil, err
	}
	body, err := editStringsXML(old, p.english, p.current, trans, p.lang)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", relPath(p.root, path), err)
	}
	if bytes.Equal(body, old) {
		return nil, nil
	}
	return &fileWrite{path: path, body: body}, nil
}

// A fileWrite is a file's new body.
type fileWrite struct {
	path string
	body []byte
}

// writeFiles writes every file or none. Each body goes to a temporary file
// beside its file, and the files are renamed into place only once every one
// is written. A file that is there must be writable, as writing it in place
// would need, and keeps its mode.
func writeFiles(files []fileWrite) (err error) {
	var temps, made []string
	defer func() {
		if err == nil {
			return
		}
		for _, t := range temps {
			os.Remove(t)
		}
		for _, dir := range made {
			os.Remove(dir)
		}
	}()
	for _, f := range files {
		dir := filepath.Dir(f.path)
		mode := fs.FileMode(0o644)
		info, err := os.Stat(f.path)
		switch {
		case err == nil:
			mode = info.Mode().Perm()
			w, err := os.OpenFile(f.path, os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			w.Close()
		case errors.Is(err, os.ErrNotExist):
			if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return err
				}
				made = append(made, dir)
			}
		default:
			return err
		}
		tmp, err := os.CreateTemp(dir, "."+filepath.Base(f.path)+".*")
		if err != nil {
			return err
		}
		temps = append(temps, tmp.Name())
		_, err = tmp.Write(f.body)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Chmod(tmp.Name(), mode)
		}
		if err != nil {
			return err
		}
	}
	for i, f := range files {
		if err := os.Rename(temps[i], f.path); err != nil {
			return err
		}
	}
	return nil
}
