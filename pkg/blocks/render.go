/*
Copyright © 2023-present, Meta Platforms, Inc. and affiliates
Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:
The above copyright notice and this permission notice shall be included in
all copies or substantial portions of the Software.
THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
THE SOFTWARE.
*/

package blocks

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"

	"gopkg.in/yaml.v3"
)

// Markers wrapped around the output of every template action while rendering.
// They contain NUL bytes, which cannot appear in valid YAML, so they never
// collide with TTP content.
const (
	valueStartMarker = "\x00ttpforge-value-start\x00"
	valueEndMarker   = "\x00ttpforge-value-end\x00"
	placeholderStem  = "ttpforgeTemplateValue"
)

var placeholderRegexp = regexp.MustCompile(placeholderStem + `(\d+)x`)

var doubleQuotedEscaper = strings.NewReplacer(
	`\`, `\\`,
	`"`, `\"`,
	"\n", `\n`,
	"\r", `\r`,
	"\t", `\t`,
)

// ExecuteTTPTemplate executes a parsed TTP template and returns the rendered
// YAML.
//
// Templates are expanded before the YAML is parsed, so a value such as
// `C:\Users\Public\test.txt` landing inside a quoted YAML string like
// `create_file: "{{ .Args.path }}"` would otherwise be read as YAML escape
// sequences (`\U...` fails to parse, `\t` silently becomes a tab).
// To avoid this, every value produced by a template action is escaped
// according to the YAML quoting style it ends up in:
//
//   - inside a double-quoted scalar: `\`, `"` and line breaks are escaped
//   - inside a single-quoted scalar: `'` is doubled
//   - anywhere else (plain scalars, block scalars such as `inline: |`,
//     or values that emit YAML structure themselves): inserted unchanged
//
// If the YAML context cannot be determined, the values are inserted unchanged,
// which matches plain `text/template` behavior.
//
// **Parameters:**
//
// tmpl: the parsed template. Its main parse tree is modified in place.
// data: the data to render the template with.
//
// **Returns:**
//
// []byte: the rendered YAML.
// error: an error if template execution fails.
func ExecuteTTPTemplate(tmpl *template.Template, data any) ([]byte, error) {
	if tmpl.Tree == nil || tmpl.Tree.Root == nil {
		var result bytes.Buffer
		if err := tmpl.Execute(&result, data); err != nil {
			return nil, err
		}
		return result.Bytes(), nil
	}

	markActions(tmpl.Tree.Root)

	var result bytes.Buffer
	if err := tmpl.Execute(&result, data); err != nil {
		return nil, err
	}
	return []byte(escapeTemplateValues(result.String())), nil
}

// markActions surrounds every output-producing action node in the list
// (recursing into if/range/with branches) with value markers.
func markActions(list *parse.ListNode) {
	if list == nil {
		return
	}
	nodes := make([]parse.Node, 0, len(list.Nodes))
	for _, node := range list.Nodes {
		switch n := node.(type) {
		case *parse.ActionNode:
			// variable declarations and assignments produce no output
			if n.Pipe != nil && len(n.Pipe.Decl) > 0 {
				nodes = append(nodes, n)
				continue
			}
			nodes = append(nodes, markerText(n.Pos, valueStartMarker), n, markerText(n.Pos, valueEndMarker))
		case *parse.IfNode:
			markActions(n.List)
			markActions(n.ElseList)
			nodes = append(nodes, n)
		case *parse.RangeNode:
			markActions(n.List)
			markActions(n.ElseList)
			nodes = append(nodes, n)
		case *parse.WithNode:
			markActions(n.List)
			markActions(n.ElseList)
			nodes = append(nodes, n)
		default:
			nodes = append(nodes, n)
		}
	}
	list.Nodes = nodes
}

func markerText(pos parse.Pos, marker string) *parse.TextNode {
	return &parse.TextNode{NodeType: parse.NodeText, Pos: pos, Text: []byte(marker)}
}

// escapeTemplateValues takes rendered output containing value markers and
// returns it with the markers removed and each value escaped for the YAML
// quoting style it appears in.
func escapeTemplateValues(rendered string) string {
	literals, values, ok := splitMarkedValues(rendered)
	if !ok || len(values) == 0 {
		return stripMarkers(rendered)
	}

	styles, ok := quotedValueStyles(literals, values)
	if !ok {
		return stripMarkers(rendered)
	}

	var out strings.Builder
	for i, value := range values {
		out.WriteString(literals[i])
		switch styles[i] {
		case yaml.DoubleQuotedStyle:
			out.WriteString(doubleQuotedEscaper.Replace(value))
		case yaml.SingleQuotedStyle:
			out.WriteString(strings.ReplaceAll(value, "'", "''"))
		default:
			out.WriteString(value)
		}
	}
	out.WriteString(literals[len(values)])
	return out.String()
}

// splitMarkedValues splits rendered output into literal text and marked
// values, so that the output is literals[0] + values[0] + literals[1] + ...
// It returns ok=false if the markers are malformed (for example because a
// value itself contained a marker).
func splitMarkedValues(rendered string) (literals, values []string, ok bool) {
	rest := rendered
	for {
		start := strings.Index(rest, valueStartMarker)
		if start < 0 {
			if strings.Contains(rest, valueEndMarker) {
				return nil, nil, false
			}
			literals = append(literals, rest)
			return literals, values, true
		}
		literal := rest[:start]
		if strings.Contains(literal, valueEndMarker) {
			return nil, nil, false
		}
		rest = rest[start+len(valueStartMarker):]
		end := strings.Index(rest, valueEndMarker)
		if end < 0 {
			return nil, nil, false
		}
		value := rest[:end]
		if strings.Contains(value, valueStartMarker) {
			return nil, nil, false
		}
		literals = append(literals, literal)
		values = append(values, value)
		rest = rest[end+len(valueEndMarker):]
	}
}

// quotedValueStyles determines which YAML quoting style each value ends up in
// by parsing the document with every value replaced by an inert placeholder.
// Values that are not inside a quoted scalar get style 0.
func quotedValueStyles(literals, values []string) ([]yaml.Style, bool) {
	var probe strings.Builder
	for i := range values {
		if strings.Contains(literals[i], placeholderStem) {
			return nil, false
		}
		probe.WriteString(literals[i])
		probe.WriteString(placeholderStem + strconv.Itoa(i) + "x")
	}
	probe.WriteString(literals[len(values)])

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(probe.String()), &doc); err != nil {
		return nil, false
	}

	styles := make([]yaml.Style, len(values))
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode {
			var style yaml.Style
			switch {
			case n.Style&yaml.DoubleQuotedStyle != 0:
				style = yaml.DoubleQuotedStyle
			case n.Style&yaml.SingleQuotedStyle != 0:
				style = yaml.SingleQuotedStyle
			}
			if style != 0 {
				for _, m := range placeholderRegexp.FindAllStringSubmatch(n.Value, -1) {
					idx, err := strconv.Atoi(m[1])
					if err == nil && idx < len(styles) {
						styles[idx] = style
					}
				}
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(&doc)
	return styles, true
}

func stripMarkers(s string) string {
	s = strings.ReplaceAll(s, valueStartMarker, "")
	return strings.ReplaceAll(s, valueEndMarker, "")
}
