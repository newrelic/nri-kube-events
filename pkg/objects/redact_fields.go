package objects

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Every kind other than Secret goes through redactObjectCopy, which replaces with the
// same HMAC marker as Secret values (see redactedValue), so a change of a redacted value
// still changes the record's hash:
//
//   - every value of a ConfigMap's data and binaryData (keys are kept);
//   - the value of every env entry of every container, wherever a container sits in the
//     object: under containers, initContainers, ephemeralContainers, sidecars or steps (a
//     list, or a map of name to container), or under a single container field (names and
//     valueFrom are kept);
//   - the value of every {name, value} entry of an env or extraEnv list, and, in any other
//     list of {name, value} or {key, value} entries (Argo CD Helm parameters, Tekton
//     params), the value of an entry whose name looks like a credential or whose value
//     looks like a token or key (tokenValue); an image tag or a replica count is kept;
//   - inside a string that holds a multi-line YAML mapping or a JSON object, such as Helm
//     values or a copy of a ConfigMap's data, every value under a top-level data,
//     binaryData or stringData key, the value of every key whose name looks like a
//     credential, and every scalar that looks like one; the text is written back with the
//     rest kept;
//   - every string under a field whose name looks like a credential (credentialName), at
//     any depth outside metadata, and every string of a map or list under such a field;
//   - every string, at any depth outside metadata, whose value looks like a credential
//     (credentialValue): a private key, a JWT, an AWS access key id, a New Relic, GitHub,
//     Slack, Stripe or Google API key, an incoming webhook URL, a URL with a password, a
//     Bearer or Basic credential, or a "password: ..." style assignment whose value looks like a token and
//     not like a word of prose, so a condition message such as "failed to refresh token:
//     connection refused" is kept;
//   - every annotation whose name looks like a credential or whose value does; every
//     annotation that holds a JSON object, such as kubectl's last-applied-configuration or
//     kapp's kapp.k14s.io/original, with the same rules applied to the object it holds; and
//     every annotation that holds a YAML manifest (a mapping with apiVersion and kind),
//     replaced whole.
//
// A string that is already exactly a marker is kept. Any other string, including one that
// only starts like a marker, goes through the same rules.
//
// Limits: a credential in a string whose field name and value both look ordinary, such as
// a password inside a container's args or a free-text field, is sent as it is. So is a
// single-line "password=supersecret" whose value holds only letters: requiring a digit or
// symbol there keeps condition messages and other prose. Labels are
// never redacted, because their values are short identifiers that selectors match on.

// credentialWords are the lowercase, punctuation-free fragments that mark a field or
// annotation name as holding a credential.
var credentialWords = []string{
	"password", "passwd", "passphrase", "secret", "token", "credential", "apikey",
	"privatekey", "accesskey", "secretkey", "clientkey", "sshkey", "tlskey", "cert",
	"authorization", "bearer", "licensekey", "dsn", "signingkey",
}

// referenceSuffixes end the lowercase, punctuation-free names of fields that refer to a
// credential by name and do not hold it, such as secretRef, secretName or tokenSecretRef.
var referenceSuffixes = []string{"ref", "refs", "name", "names", "namespace"}

// referenceLeaves are the field names, inside a credential-named map, whose strings are
// identifiers of the credential and not its value, as in secretKeyRef: {name, key}.
var referenceLeaves = map[string]bool{
	"name": true, "namespace": true, "kind": true, "apiVersion": true,
	"optional": true, "mountPath": true, "mode": true, "items": true,
}

// pairedReferenceLeaves are identifiers only in a map that refers to a credential, see
// referencePair. Elsewhere, as in credentials: {key, path} or apiKey: {name, key}, they
// may hold the credential.
var pairedReferenceLeaves = map[string]bool{"key": true, "path": true}

// referencePair reports whether a map, the value of field, refers to a credential by key:
// a *SecretRef or *KeyRef with a name, such as secretKeyRef or passwordSecretRef {name,
// key}, or an element of a volume's items {key, path}. Another ref below a credential-named
// field, such as gitRef, may hold the credential, so its key is redacted. has reports
// whether the map holds a field.
func referencePair(field string, has func(string) bool) bool {
	if field == "items" {
		return has("key") && has("path")
	}
	n := strings.TrimSuffix(normalizeName(field), "s")
	return (strings.HasSuffix(n, "secretref") || strings.HasSuffix(n, "keyref")) && has("name")
}

// isReference reports whether a field below a credential-named field holds an identifier
// of the credential, such as name or secretName, and not its value. paired is set when the
// map that holds field is a referencePair.
func isReference(field string, paired bool) bool {
	if referenceLeaves[field] {
		return true
	}
	if pairedReferenceLeaves[field] {
		return paired
	}
	n := normalizeName(field)
	for _, s := range referenceSuffixes {
		if strings.HasSuffix(n, s) {
			return true
		}
	}
	return false
}

// credentialShortNames are short names that hold a credential only as the whole name.
var credentialShortNames = map[string]bool{"pass": true, "pw": true, "pwd": true, "auth": true}

// credentialName reports whether a field or annotation name looks like it holds a
// credential, and does not merely refer to one.
func credentialName(name string) bool {
	n := normalizeName(name)
	if credentialShortNames[n] {
		return true
	}
	matched := false
	for _, w := range credentialWords {
		if strings.Contains(n, w) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	for _, s := range referenceSuffixes {
		if strings.HasSuffix(n, s) {
			return false
		}
	}
	return true
}

func normalizeName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var credentialValuePatterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.`),
	regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`),
	regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/\s:@]+:[^/\s@]+@`),
	// New Relic user, insights and browser keys, and license keys.
	regexp.MustCompile(`\bNR(AK|II|IQ|JS)-[A-Z0-9]{27}\b`),
	regexp.MustCompile(`\b[0-9a-f]{36}NRAL\b`),
	// GitHub, Slack, Stripe and Google API tokens.
	regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,})`),
	regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\b[rs]k_live_[A-Za-z0-9]{10,}`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`),
	// Incoming webhook URLs, whose path is the credential.
	regexp.MustCompile(`hooks\.slack\.com/(services|workflows)/|discord(app)?\.com/api/webhooks/|\.webhook\.office\.com/`),
}

// credentialHints are substrings one of which every credentialValuePatterns match holds, so
// that most strings skip the regular expressions.
var credentialHints = []string{
	"PRIVATE KEY", "eyJ", "AKIA", "ASIA", "://", "NRAK-", "NRII-", "NRIQ-", "NRJS-", "NRAL",
	"gh", "github_pat_", "xox", "k_live_", "AIza", "hooks.", "webhook",
}

// schemePattern matches an HTTP Authorization value, Bearer or Basic and its credential,
// and captures the credential.
var schemePattern = regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+([A-Za-z0-9+/=._~-]{12,})`)

// assignmentPattern matches a "password: value" style assignment and captures the value.
var assignmentPattern = regexp.MustCompile(`(?i)(password|passwd|pwd|secret|token|api[_-]?key)["']?\s*[=:]\s*["']?([^\s"',}]+)`)

// markerPattern matches a marker redactedValue or redactedWhole wrote.
var markerPattern = regexp.MustCompile(`^<redacted(?: len=\d+(?: hmac=[0-9a-f]{16})?)?>$`)

// minAssignedValue is the shortest value of an assignment that counts as a credential.
const minAssignedValue = 6

// tokenLike reports whether the value of an assignment looks like a credential and not a
// word: in a multi-line string (a config file) any value of minAssignedValue characters,
// and in a single line one that also holds a digit or a symbol.
func tokenLike(value string, multiline bool) bool {
	if len(value) < minAssignedValue {
		return false
	}
	if multiline {
		return true
	}
	return strings.IndexFunc(value, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	}) >= 0
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func matchesAny(res []*regexp.Regexp, s string) bool {
	for _, re := range res {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// minCredentialValue is the shortest string credentialValue checks.
const minCredentialValue = 8

// credentialValue reports whether s looks like it holds a credential. A cheap substring
// check skips the regular expressions for most strings.
func credentialValue(s string) bool {
	if len(s) < minCredentialValue {
		return false
	}
	if containsAny(s, credentialHints) && matchesAny(credentialValuePatterns, s) {
		return true
	}
	// A credential after Bearer or Basic holds a digit or a symbol, which keeps prose such
	// as "basic authentication".
	for _, m := range schemePattern.FindAllStringSubmatch(s, -1) {
		if tokenLike(m[1], false) {
			return true
		}
	}
	if !strings.ContainsAny(s, "=:") {
		return false
	}
	multiline := strings.Contains(s, "\n")
	for _, m := range assignmentPattern.FindAllStringSubmatch(s, -1) {
		if tokenLike(m[2], multiline) {
			return true
		}
	}
	return false
}

// redactObjectCopy redacts out, a deep copy of an object of any kind other than Secret
// that the caller owns, in place, and returns it.
func redactObjectCopy(out map[string]any, key []byte) map[string]any {
	kind, _ := out["kind"].(string)
	apiVersion, _ := out["apiVersion"].(string)
	if kind == "ConfigMap" && apiVersion == "v1" {
		redactConfigMapData(out, key)
	}
	for field, v := range out {
		switch field {
		case "metadata", "apiVersion", "kind":
			continue
		}
		out[field] = redactTree(field, v, key, false)
	}
	if meta, ok := out["metadata"].(map[string]any); ok {
		redactObjectAnnotations(meta, key)
	}
	return out
}

// redactConfigMapData replaces every value of data and binaryData. A field in another
// shape than map[string]any is replaced whole.
func redactConfigMapData(cm map[string]any, key []byte) {
	for _, field := range []string{"data", "binaryData"} {
		v, present := cm[field]
		if !present || v == nil {
			continue
		}
		values, ok := v.(map[string]any)
		if !ok {
			cm[field] = redactedWhole
			continue
		}
		for k, val := range values {
			if field == "binaryData" {
				values[k] = redactedValue(decodeData(val), key)
			} else {
				values[k] = redactedValue(plainValue(val), key)
			}
		}
	}
}

// redactTree returns v, the value of field, with its credentials replaced. inCredential is
// set below a credential-named field, where every string is redacted except the identifier
// fields in referenceLeaves.
func redactTree(field string, v any, key []byte, inCredential bool) any {
	return redactTreeIn(field, v, key, inCredential, false)
}

// redactTreeIn is redactTree for the value of field in a map, where paired is set when
// that map is a referencePair.
func redactTreeIn(field string, v any, key []byte, inCredential, paired bool) any {
	cred := inCredential || credentialName(field)
	switch t := v.(type) {
	case string:
		return redactString(field, t, key, inCredential, paired)
	case map[string]any:
		redactMap(field, t, key, cred)
		return t
	case []any:
		for i, val := range t {
			if cm, ok := val.(map[string]any); ok && isContainerList(field) {
				redactContainer(cm, key)
				continue
			}
			t[i] = redactTree(field, val, key, cred)
		}
		return t
	default:
		return v
	}
}

// redactString returns the string t, the value of field, with its credentials replaced.
func redactString(field, t string, key []byte, inCredential, paired bool) string {
	if t == "" || markerPattern.MatchString(t) {
		return t
	}
	if credentialName(field) || (inCredential && !isReference(field, paired)) {
		return redactedValue([]byte(t), key)
	}
	if text, ok := redactStructuredText(t, key); ok {
		return text
	}
	if credentialValue(t) {
		return redactedValue([]byte(t), key)
	}
	return t
}

// redactMap redacts t, the map value of field, in place: as a container, as a map of name
// to container, or by the tree rules. cred is set below a credential-named field.
func redactMap(field string, t map[string]any, key []byte, cred bool) {
	switch {
	case field == "container":
		redactContainer(t, key)
	case isContainerList(field):
		for k, c := range t {
			if cm, ok := c.(map[string]any); ok {
				redactContainer(cm, key)
			} else {
				t[k] = redactTree(k, c, key, cred)
			}
		}
	default:
		redactNameValue(field, t, key)
		paired := referencePair(field, func(k string) bool { _, ok := t[k]; return ok })
		kind, _ := t["kind"].(string)
		_, typed := t["apiVersion"]
		dataObject := typed && dataKinds[kind]
		for k, val := range t {
			if dataObject && dataFields[k] {
				t[k] = redactAllStrings(val, key)
				continue
			}
			t[k] = redactTreeIn(k, val, key, cred, paired)
		}
	}
}

// envLists are the list fields whose {name, value} entries are environment variables, all
// of whose values are redacted.
var envLists = map[string]bool{"env": true, "extraEnv": true}

// redactNameValue replaces the value of entry, an element of the list field, when entry is
// a {name, value} or {key, value} pair that may hold a credential: every pair of a list in
// envLists, and in any other list, such as Argo CD Helm parameters or Tekton params, a pair
// whose name looks like a credential or whose value looks like a token or key. Other
// parameters, such as an image tag or a replica count, are kept.
func redactNameValue(field string, entry map[string]any, key []byte) {
	name, isString := entry["name"].(string)
	if !isString {
		name, isString = entry["key"].(string)
	}
	val, has := entry["value"]
	if !has || !isString {
		return
	}
	str, _ := val.(string)
	if envLists[field] || credentialName(name) || credentialValue(str) || tokenValue(str) {
		redactEnvValue(entry, key)
	}
}

// minTokenValue is the shortest string tokenValue treats as a token.
const minTokenValue = 24

// tokenValue reports whether s looks like a generated token or key: at least minTokenValue
// characters with no space or colon, holding both letters and digits. A git commit or image
// digest, all hexadecimal, does not count.
func tokenValue(s string) bool {
	if len(s) < minTokenValue || strings.ContainsAny(s, " \t\n:") {
		return false
	}
	letters, digits, hexOnly := false, false, true
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits = true
		case (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F'):
			letters = true
		case (r >= 'g' && r <= 'z') || (r >= 'G' && r <= 'Z'):
			letters, hexOnly = true, false
		default:
			hexOnly = false
		}
	}
	return letters && digits && !hexOnly
}

func isContainerList(field string) bool {
	switch field {
	case "containers", "initContainers", "ephemeralContainers", "sidecars", "steps":
		return true
	}
	return false
}

// redactContainer redacts the value of every env entry of a container, then the rest of
// the container by the general rules.
func redactContainer(c map[string]any, key []byte) {
	env, _ := c["env"].([]any)
	for _, e := range env {
		if entry, ok := e.(map[string]any); ok {
			redactEnvValue(entry, key)
		}
	}
	for k, val := range c {
		if k == "env" {
			continue
		}
		c[k] = redactTree(k, val, key, false)
	}
}

// redactEnvValue replaces the value of one env entry. A value of another type than string
// is replaced whole.
func redactEnvValue(entry map[string]any, key []byte) {
	val, present := entry["value"]
	switch s, isString := val.(string); {
	case !present || val == nil || (isString && s == ""):
	case isString:
		entry["value"] = redactedValue([]byte(s), key)
	default:
		entry["value"] = redactedWhole
	}
}

// redactObjectAnnotations redacts the annotations of a non-Secret object: the
// last-applied-configuration by the object rules, and any other whose name or value looks
// like a credential.
func redactObjectAnnotations(meta map[string]any, key []byte) {
	redact := func(name, value string) string {
		switch {
		case name == lastAppliedAnnotation || isJSONObject(value):
			return redactLastAppliedObject(value, key)
		case credentialName(name) || isYAMLManifest(value):
			return redactedValue([]byte(value), key)
		}
		if text, ok := redactStructuredText(value, key); ok {
			return text
		}
		if credentialValue(value) {
			return redactedValue([]byte(value), key)
		}
		return value
	}
	switch ann := meta["annotations"].(type) {
	case map[string]any:
		for k, v := range ann {
			if s, ok := v.(string); ok {
				ann[k] = redact(k, s)
			}
		}
	case map[string]string:
		copied := make(map[string]string, len(ann))
		for k, v := range ann {
			copied[k] = redact(k, v)
		}
		meta["annotations"] = copied
	}
}

// redactLastAppliedObject applies Redact to the object that an annotation of a non-Secret
// holds as JSON, such as last-applied-configuration or kapp.k14s.io/original. A value that
// does not parse as a JSON object is replaced whole.
func redactLastAppliedObject(raw string, key []byte) string {
	var applied map[string]any
	if err := json.Unmarshal([]byte(raw), &applied); err != nil {
		return redactedValue([]byte(raw), key)
	}
	if _, isObject := applied["kind"]; !isObject {
		// JSON that is not a Kubernetes object, such as a copy of data, by the text rules.
		if text, ok := redactStructuredText(raw, key); ok {
			return text
		}
	}
	s, err := serialize(Redact(applied, key))
	if err != nil {
		return redactedValue([]byte(raw), key)
	}
	return s
}

// isYAMLManifest reports whether some YAML document in s is a mapping with apiVersion and
// kind, the shape of an embedded Kubernetes manifest.
func isYAMLManifest(s string) bool {
	if !strings.Contains(s, "apiVersion") || !strings.Contains(s, "kind") {
		return false
	}
	dec := yaml.NewDecoder(strings.NewReader(s))
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); err != nil {
			// A stream that does not decode as mappings is treated as a manifest when it
			// names both keys, so redaction fails closed.
			return !errors.Is(err, io.EOF) && strings.Contains(s, "apiVersion:") && strings.Contains(s, "kind:")
		}
		if _, ok := doc["apiVersion"]; ok {
			if _, ok := doc["kind"]; ok {
				return true
			}
		}
	}
}

// redactStructuredText redacts s when it is a multi-line YAML mapping or a JSON object, such
// as an Argo CD Application's Helm values or an annotation copy of a ConfigMap's data: the
// value of every key whose name looks like a credential, and every scalar that looks like
// one, is replaced with a marker, and the text is written back. Every document of a YAML
// stream is redacted, so a Secret after a --- is not sent as it is; a stream whose later
// document does not decode is replaced whole. It reports false when s is neither, and the
// caller then judges s as a plain string. A JSON object is written back as compact JSON;
// YAML is written back as YAML, comments kept.
func redactStructuredText(s string, key []byte) (string, bool) {
	trimmed := strings.TrimSpace(s)
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) != nil {
			return "", false
		}
		for k, v := range obj {
			if dataFields[k] {
				obj[k] = redactAllStrings(v, key)
				continue
			}
			obj[k] = redactTree(k, v, key, false)
		}
		out, err := serialize(obj)
		if err != nil {
			return redactedValue([]byte(s), key), true
		}
		return out, true
	}
	if !strings.Contains(trimmed, "\n") || !strings.Contains(trimmed, ":") {
		return "", false
	}
	docs, err := decodeYAMLDocuments(s)
	if !slices.ContainsFunc(docs, isYAMLCollection) {
		return "", false
	}
	if err != nil {
		// A later document does not decode, so its values cannot be judged.
		return redactedValue([]byte(s), key), true
	}
	changed := false
	for _, doc := range docs {
		changed = redactYAMLDocument(doc.Content[0], key) || changed
	}
	if !changed {
		return s, true
	}
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(yamlIndent)
	for _, doc := range docs {
		if err := enc.Encode(doc); err != nil {
			return redactedValue([]byte(s), key), true
		}
	}
	if err := enc.Close(); err != nil {
		return redactedValue([]byte(s), key), true
	}
	return b.String(), true
}

// yamlIndent is the indent yaml.Marshal writes, kept for text written back.
const yamlIndent = 4

// decodeYAMLDocuments decodes every document of the YAML stream s, such as a manifest of a
// ConfigMap and a Secret separated by ---. Empty documents are left out.
func decodeYAMLDocuments(s string) ([]*yaml.Node, error) {
	dec := yaml.NewDecoder(strings.NewReader(s))
	var docs []*yaml.Node
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				return docs, nil
			}
			return docs, err
		}
		if len(doc.Content) > 0 {
			docs = append(docs, &doc)
		}
	}
}

// isYAMLCollection reports whether doc holds a mapping or a sequence. A stream is redacted
// when any of its documents does, so one that opens with a comment-only document, as helm
// template output does, or with null or a list, is not sent as it is.
func isYAMLCollection(doc *yaml.Node) bool {
	k := doc.Content[0].Kind
	return k == yaml.MappingNode || k == yaml.SequenceNode
}

// redactYAMLDocument redacts the top-level mapping of one YAML document: every value under
// a data, binaryData or stringData key, and below any other key what the tree rules redact.
// A document that is not a mapping, such as a list or a scalar, gets the tree rules too. It
// reports whether it replaced any value.
func redactYAMLDocument(top *yaml.Node, key []byte) bool {
	if top.Kind != yaml.MappingNode {
		return redactYAMLValue(top, "", key, false, false)
	}
	changed := false
	for i := 0; i+1 < len(top.Content); i += 2 {
		k, v := top.Content[i], top.Content[i+1]
		if dataFields[k.Value] {
			changed = markAllYAML(v, key) || changed
		} else {
			changed = redactYAMLNode(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{k, v}}, "", key, false) || changed
		}
	}
	return changed
}

// redactYAMLValue redacts v, the value of field: a scalar or the value an alias repeats is
// replaced when redact is set, and a scalar also when it looks like a credential; below a
// mapping or a sequence, the tree rules apply. inCredential is set below a credential-named
// key. It reports whether it replaced any value.
func redactYAMLValue(v *yaml.Node, field string, key []byte, inCredential, redact bool) bool {
	switch v.Kind {
	case yaml.ScalarNode:
		return markYAMLScalar(v, key, redact)
	case yaml.AliasNode:
		return redact && markAllYAML(v, key)
	case yaml.MappingNode, yaml.SequenceNode, yaml.DocumentNode:
	}
	return redactYAMLNode(v, field, key, inCredential)
}

// redactYAMLNode replaces, below n, the scalar values that the tree rules would redact, and
// reports whether it replaced any. field is the key n is the value of, and inCredential is
// set below a credential-named key.
func redactYAMLNode(n *yaml.Node, field string, key []byte, inCredential bool) bool {
	changed := false
	switch n.Kind {
	case yaml.MappingNode:
		paired := referencePair(field, func(name string) bool { return yamlMappingHas(n, name) })
		dataObject := yamlMappingHas(n, "apiVersion") && dataKinds[yamlMappingValue(n, "kind")]
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if dataObject && dataFields[k.Value] {
				changed = markAllYAML(v, key) || changed
				continue
			}
			cred := inCredential || credentialName(k.Value)
			redact := cred && (!inCredential || !isReference(k.Value, paired))
			changed = redactYAMLValue(v, k.Value, key, cred, redact) || changed
		}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			changed = redactYAMLValue(c, field, key, inCredential, inCredential) || changed
		}
	case yaml.DocumentNode, yaml.AliasNode, yaml.ScalarNode:
	}
	return changed
}

// yamlMappingHas reports whether the mapping n holds the key name.
func yamlMappingHas(n *yaml.Node, name string) bool {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == name {
			return true
		}
	}
	return false
}

// yamlMappingValue returns the scalar value of the key name in the mapping n, or "".
func yamlMappingValue(n *yaml.Node, name string) string {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == name && n.Content[i+1].Kind == yaml.ScalarNode {
			return n.Content[i+1].Value
		}
	}
	return ""
}

// markYAMLScalar replaces the scalar n with a marker when redact is set or its value looks
// like a credential, and reports whether it did.
func markYAMLScalar(n *yaml.Node, key []byte, redact bool) bool {
	if n.Value == "" || markerPattern.MatchString(n.Value) || (!redact && !credentialValue(n.Value)) {
		return false
	}
	n.Value, n.Tag, n.Style = redactedValue([]byte(n.Value), key), "!!str", yaml.DoubleQuotedStyle
	return true
}

// dataFields are the top-level keys of a text copy of a ConfigMap or Secret whose values
// are all redacted, as the object's own data is.
var dataFields = map[string]bool{"data": true, "binaryData": true, "stringData": true}

// dataKinds are the kinds whose dataFields are all redacted wherever an object of the kind
// is embedded, such as a Secret in the items of a List or in a CRD's list of resources.
var dataKinds = map[string]bool{"Secret": true, "ConfigMap": true}

// redactAllStrings replaces every string below v with a marker.
func redactAllStrings(v any, key []byte) any {
	switch t := v.(type) {
	case string:
		if t == "" || markerPattern.MatchString(t) {
			return t
		}
		return redactedValue([]byte(t), key)
	case map[string]any:
		for k, val := range t {
			t[k] = redactAllStrings(val, key)
		}
	case []any:
		for i, val := range t {
			t[i] = redactAllStrings(val, key)
		}
	}
	return v
}

// markAllYAML replaces every scalar below n with a marker, and reports whether it did. An
// alias is followed to the value it repeats, such as the value of foo in foo: &p hunter2
// and password: *p, so that value is redacted at its anchor and every use of it.
func markAllYAML(n *yaml.Node, key []byte) bool {
	return markAllYAMLOnce(n, key, map[*yaml.Node]bool{})
}

// markAllYAMLOnce is markAllYAML over nodes not in seen. Each node is visited once, so an
// anchor that holds an alias to itself, as in a: &x [*x], terminates, and anchors nested
// through aliases cost time linear in the text, not exponential in the nesting.
func markAllYAMLOnce(n *yaml.Node, key []byte, seen map[*yaml.Node]bool) bool {
	if n == nil || seen[n] {
		return false
	}
	seen[n] = true
	switch n.Kind {
	case yaml.ScalarNode:
		return markYAMLScalar(n, key, true)
	case yaml.AliasNode:
		return markAllYAMLOnce(n.Alias, key, seen)
	case yaml.DocumentNode, yaml.SequenceNode, yaml.MappingNode:
	}
	changed := false
	for _, c := range n.Content {
		changed = markAllYAMLOnce(c, key, seen) || changed
	}
	return changed
}
