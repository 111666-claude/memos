// Package actionitem defines the transport-independent binding and resolution
// rules that connect Markdown task checkboxes in Space memos to responsible
// members.
//
// A link binds one checkbox through two anchors together: the checkbox's
// content version (a hash of its normalized label) and its stable structural
// position (the root-to-list-item child-index path). When the memo body is
// rearranged, Resolve locates the current checkbox deterministically. A link
// whose anchor no longer yields exactly one checkbox is reported as pending
// confirmation and is never attached to a same-named sibling by guessing.
package actionitem

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"html"
	"regexp"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	gast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

// Checkbox is one GFM task checkbox parsed from memo Markdown.
type Checkbox struct {
	// Path is the stable structural position of the owning list item: the
	// child ordinal at every level from the document root to the ListItem
	// node, for example [1,0] is the first item of the second top-level block.
	Path []int
	// Index is the document-order ordinal of this checkbox among every task
	// checkbox in the content.
	Index int
	// Label is the whitespace-normalized plain-text label.
	Label string
	// ContentHash is the SHA-256 hex digest of Label; it is the checkbox's
	// content version.
	ContentHash string
	// SameLabelOrdinal is the zero-based ordinal among checkboxes sharing the
	// same ContentHash, which separates two identically named checkboxes.
	SameLabelOrdinal int
	// Checked reports the checkbox's Markdown checked state.
	Checked bool
}

// Anchor is the immutable position-and-content binding stored with an action
// item when the association is created or explicitly confirmed.
type Anchor struct {
	// Path is the stable structural position captured at bind time.
	Path []int
	// ContentHash is the content version captured at bind time.
	ContentHash string
	// Label is the label snapshot captured at bind time for display and
	// diagnostics.
	Label string
	// SameLabelOrdinal is the same-label ordinal captured at bind time.
	SameLabelOrdinal int
}

// Status is the resolution outcome of one anchor against current content.
type Status int

const (
	// StatusUnspecified is the zero value and is never returned by Resolve.
	StatusUnspecified Status = iota
	// StatusActive means the anchor uniquely locates exactly one current
	// checkbox.
	StatusActive
	// StatusPendingConfirmation means the checkbox is missing, its content
	// changed, or the anchor matches more than one same-named checkbox.
	StatusPendingConfirmation
)

// Resolution is the result of resolving an Anchor against parsed checkboxes.
type Resolution struct {
	// Status is the resolution outcome.
	Status Status
	// Target is the uniquely located current checkbox when StatusActive.
	Target *Checkbox
	// Candidates holds the current checkboxes sharing the anchor's content
	// hash when resolution is ambiguous; it is empty for a missing or
	// content-changed anchor.
	Candidates []Checkbox
}

// whitespacePattern collapses every run of Unicode whitespace, including line
// breaks inside a wrapped label, to a single ASCII space.
var whitespacePattern = regexp.MustCompile(`\s+`)

// NormalizeLabel returns the canonical label text used for content
// fingerprinting: HTML entities are decoded, line endings normalized, and
// whitespace runs collapsed and trimmed.
func NormalizeLabel(label string) string {
	label = strings.ReplaceAll(label, "\r\n", "\n")
	label = strings.ReplaceAll(label, "\r", "\n")
	label = html.UnescapeString(label)
	return strings.TrimSpace(whitespacePattern.ReplaceAllString(label, " "))
}

// Fingerprint returns the content-version hash of a normalized label.
func Fingerprint(normalizedLabel string) string {
	sum := sha256.Sum256([]byte(normalizedLabel))
	return hex.EncodeToString(sum[:])
}

// AnchorFromCheckbox builds the stored anchor for a parsed checkbox.
func AnchorFromCheckbox(checkbox Checkbox) Anchor {
	return Anchor{
		Path:             append([]int(nil), checkbox.Path...),
		ContentHash:      checkbox.ContentHash,
		Label:            checkbox.Label,
		SameLabelOrdinal: checkbox.SameLabelOrdinal,
	}
}

// PathKey encodes a structural path as a stable string for storage and maps.
// Empty paths encode as the empty string.
func PathKey(path []int) string {
	parts := make([]string, 0, len(path))
	for _, segment := range path {
		parts = append(parts, strconv.Itoa(segment))
	}
	return strings.Join(parts, "/")
}

// ParsePathKey decodes a PathKey produced by PathKey.
func ParsePathKey(key string) ([]int, error) {
	if key == "" {
		return nil, nil
	}
	segments := strings.Split(key, "/")
	path := make([]int, 0, len(segments))
	for _, segment := range segments {
		value, err := strconv.Atoi(segment)
		if err != nil || value < 0 {
			return nil, strconv.ErrSyntax
		}
		path = append(path, value)
	}
	return path, nil
}

// taskMarkdown is a dedicated parser with the GFM task-list extension. The
// repository's general markdown service configures the same extension, but the
// action-item rules need only the task AST and stay usable without a service.
var taskMarkdown = goldmark.New(goldmark.WithExtensions(extension.TaskList))

// rawCheckbox is the document-order extraction before label normalization and
// same-label ordinal assignment.
type rawCheckbox struct {
	path    []int
	label   string
	checked bool
}

// ParseCheckboxes extracts every GFM task checkbox from content in document
// order, assigning content hashes and same-label ordinals.
func ParseCheckboxes(content string) ([]Checkbox, error) {
	source := []byte(content)
	document := taskMarkdown.Parser().Parse(text.NewReader(source))

	var raw []rawCheckbox
	collectCheckboxes(document, nil, source, &raw)

	checkboxes := make([]Checkbox, 0, len(raw))
	labelOrdinals := make(map[string]int, len(raw))
	for index, item := range raw {
		label := NormalizeLabel(item.label)
		contentHash := Fingerprint(label)
		ordinal := labelOrdinals[contentHash]
		labelOrdinals[contentHash]++
		checkboxes = append(checkboxes, Checkbox{
			Path:             append([]int(nil), item.path...),
			Index:            index,
			Label:            label,
			ContentHash:      contentHash,
			SameLabelOrdinal: ordinal,
			Checked:          item.checked,
		})
	}
	return checkboxes, nil
}

// collectCheckboxes walks the AST in document order. `path` is the child-index
// path from the document root to `node`.
func collectCheckboxes(node gast.Node, path []int, source []byte, out *[]rawCheckbox) {
	if listItem, ok := node.(*gast.ListItem); ok {
		if label, checked, found := taskCheckboxLabel(listItem, source); found {
			*out = append(*out, rawCheckbox{
				path:    append([]int(nil), path...),
				label:   label,
				checked: checked,
			})
		}
	}

	childIndex := 0
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		childPath := make([]int, 0, len(path)+1)
		childPath = append(childPath, path...)
		childPath = append(childPath, childIndex)
		collectCheckboxes(child, childPath, source, out)
		childIndex++
	}
}

// taskCheckboxLabel returns the plain-text label and checked state of a list
// item whose first block carries a TaskCheckBox marker. Nested lists belong to
// child list items and are not inspected here.
func taskCheckboxLabel(listItem *gast.ListItem, source []byte) (string, bool, bool) {
	for block := listItem.FirstChild(); block != nil; block = block.NextSibling() {
		var container gast.Node
		switch blockNode := block.(type) {
		case *gast.TextBlock:
			container = blockNode
		case *gast.Paragraph:
			container = blockNode
		default:
			// A nested list or another block follows the task paragraph; the
			// task marker, if any, is in the first text block above.
			continue
		}

		checkBox, ok := container.FirstChild().(*east.TaskCheckBox)
		if !ok {
			continue
		}

		var label bytes.Buffer
		appendInlineText(container, source, &label)
		return label.String(), checkBox.IsChecked, true
	}
	return "", false, false
}

// appendInlineText writes the displayed plain text of an inline container. The
// TaskCheckBox marker itself carries no label text and is skipped.
func appendInlineText(node gast.Node, source []byte, buffer *bytes.Buffer) {
	switch current := node.(type) {
	case *east.TaskCheckBox:
		return
	case *gast.Text:
		value := current.Segment.Value(source)
		if current.IsRaw() || !bytes.ContainsAny(value, "\\&") {
			buffer.Write(value)
			return
		}
		// Decode backslash escapes and entities the same way rendered text does
		// so anchors match the visible label for formatted input.
		unescaped := make([]byte, 0, len(value))
		for i := 0; i < len(value); i++ {
			if value[i] == '\\' && i+1 < len(value) {
				i++
			}
			unescaped = append(unescaped, value[i])
		}
		buffer.WriteString(html.UnescapeString(string(unescaped)))
	case *gast.CodeSpan:
		for child := current.FirstChild(); child != nil; child = child.NextSibling() {
			if textNode, ok := child.(*gast.Text); ok {
				buffer.Write(textNode.Segment.Value(source))
			}
		}
	default:
		for child := node.FirstChild(); child != nil; child = child.NextSibling() {
			appendInlineText(child, source, buffer)
		}
	}
}

// MatchSelector returns the current checkbox matching a client-supplied
// selector. The stable path and content version must both agree; the same-label
// ordinal is not used to choose among duplicates, so a stale or ambiguous
// selector never resolves to a different same-named item.
func MatchSelector(checkboxes []Checkbox, path []int, contentHash string) *Checkbox {
	if contentHash == "" {
		return nil
	}
	key := PathKey(path)
	for i := range checkboxes {
		if PathKey(checkboxes[i].Path) == key && checkboxes[i].ContentHash == contentHash {
			target := checkboxes[i]
			return &target
		}
	}
	return nil
}

// Resolve locates an anchor in the current parsed checkboxes.
//
// Resolution is deliberately conservative:
//  1. The stored stable path still holds a checkbox with the same content
//     version: the position and content agree, so it is uniquely located.
//  2. Otherwise, if exactly one current checkbox has the bound content
//     version, the item moved alone and is followed by its content version.
//  3. Otherwise (no content match, or several same-named matches) the link is
//     pending confirmation. No ordinal guess or label-only fallback attaches
//     the link to another same-named checkbox.
func Resolve(anchor Anchor, checkboxes []Checkbox) Resolution {
	if anchor.ContentHash == "" {
		return Resolution{Status: StatusPendingConfirmation}
	}

	byPath := make(map[string]*Checkbox, len(checkboxes))
	contentMatches := make([]Checkbox, 0)
	for i := range checkboxes {
		checkbox := checkboxes[i]
		copy := checkbox
		byPath[PathKey(checkbox.Path)] = &copy
		if checkbox.ContentHash == anchor.ContentHash {
			contentMatches = append(contentMatches, copy)
		}
	}

	if target := byPath[PathKey(anchor.Path)]; target != nil && target.ContentHash == anchor.ContentHash {
		return Resolution{Status: StatusActive, Target: target}
	}

	if len(contentMatches) == 1 {
		target := contentMatches[0]
		return Resolution{Status: StatusActive, Target: &target}
	}

	return Resolution{Status: StatusPendingConfirmation, Candidates: contentMatches}
}
