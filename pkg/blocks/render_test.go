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
	"testing"
	"text/template"

	"github.com/Masterminds/sprig/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRenderTemplatedTTPQuotedValues covers issue #622: template values that
// land inside quoted YAML scalars must not be interpreted as YAML escapes.
func TestRenderTemplatedTTPQuotedValues(t *testing.T) {
	testCases := []struct {
		name         string
		content      string
		args         map[string]any
		expectedPath string
	}{
		{
			name: "windows path in double-quoted create_file",
			content: `name: repro
steps:
  - name: write_file
    create_file: "{{.Args.target_path}}"
    contents: |
      hello
`,
			args:         map[string]any{"target_path": `C:\Users\Public\test.txt`},
			expectedPath: `C:\Users\Public\test.txt`,
		},
		{
			name: "backslash escapes that would silently change the value",
			content: `name: silent
steps:
  - name: write_file
    create_file: "{{.Args.target_path}}"
    contents: hello
`,
			args:         map[string]any{"target_path": `C:\temp\new\file.txt`},
			expectedPath: `C:\temp\new\file.txt`,
		},
		{
			name: "value with double quotes inside a double-quoted scalar",
			content: `name: dq
steps:
  - name: write_file
    create_file: "prefix-{{.Args.target_path}}-suffix"
    contents: hello
`,
			args:         map[string]any{"target_path": `a"b\c`},
			expectedPath: `prefix-a"b\c-suffix`,
		},
		{
			name: "value with a single quote inside a single-quoted scalar",
			content: `name: sq
steps:
  - name: write_file
    create_file: '{{.Args.target_path}}'
    contents: hello
`,
			args:         map[string]any{"target_path": `C:\Users\O'Brien\test.txt`},
			expectedPath: `C:\Users\O'Brien\test.txt`,
		},
		{
			name: "plain scalar is unchanged",
			content: `name: plain
steps:
  - name: write_file
    create_file: {{.Args.target_path}}
    contents: hello
`,
			args:         map[string]any{"target_path": `C:\Users\Public\test.txt`},
			expectedPath: `C:\Users\Public\test.txt`,
		},
		{
			name: "quote pipeline still works",
			content: `name: quote
steps:
  - name: write_file
    create_file: {{.Args.target_path | quote}}
    contents: hello
`,
			args:         map[string]any{"target_path": `C:\Users\Public\test.txt`},
			expectedPath: `C:\Users\Public\test.txt`,
		},
		{
			name: "values inside range and if blocks",
			content: `name: control
steps:
{{- range $i, $p := .Args.paths }}
{{- if eq $i 0 }}
  - name: write_file
    create_file: "{{ $p }}"
    contents: hello
{{- end }}
{{- end }}
`,
			args:         map[string]any{"paths": []string{`C:\Users\x.txt`, `C:\Users\y.txt`}},
			expectedPath: `C:\Users\x.txt`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ttp, err := RenderTemplatedTTP(tc.content, RenderParameters{Args: tc.args})
			require.NoError(t, err)
			require.Len(t, ttp.Steps, 1)
			step, ok := ttp.Steps[0].action.(*CreateFileStep)
			require.True(t, ok)
			assert.Equal(t, tc.expectedPath, step.Path)
		})
	}
}

func TestExecuteTTPTemplateLeavesNonQuotedContextsAlone(t *testing.T) {
	content := `name: blocks
args:
  - name: p
steps:
  - name: s
    inline: |
      echo "{{ .Args.p }}"
      type '{{ .Args.p }}'
    # comment {{ .Args.p }}
{{ .Args.extra | indent 2 }}
`
	tmpl, err := template.New("ttp").Funcs(sprig.TxtFuncMap()).Parse(content)
	require.NoError(t, err)

	out, err := ExecuteTTPTemplate(tmpl, RenderParameters{Args: map[string]any{
		"p":     `C:\Users\it's "here"`,
		"extra": "- name: s2\n  inline: echo hi",
	}})
	require.NoError(t, err)

	expected := `name: blocks
args:
  - name: p
steps:
  - name: s
    inline: |
      echo "C:\Users\it's "here""
      type 'C:\Users\it's "here"'
    # comment C:\Users\it's "here"
  - name: s2
    inline: echo hi
`
	assert.Equal(t, expected, string(out))
}

func TestExecuteTTPTemplateFallsBackOnInvalidYAML(t *testing.T) {
	tmpl, err := template.New("ttp").Parse("key: [\"{{ .V }}\"\n")
	require.NoError(t, err)

	out, err := ExecuteTTPTemplate(tmpl, map[string]string{"V": `a\b`})
	require.NoError(t, err)
	assert.Equal(t, "key: [\"a\\b\"\n", string(out))
}
