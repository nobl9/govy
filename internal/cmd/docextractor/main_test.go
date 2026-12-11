package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nobl9/govy/internal"
	"github.com/nobl9/govy/internal/assert"
)

const fatalHelperEnv = "GOVY_DOCEXTRACTOR_FATAL_HELPER"

type fatalLog struct {
	Time   string `json:"time"`
	Level  string `json:"level"`
	Source struct {
		Function string `json:"function"`
		File     string `json:"file"`
		Line     int    `json:"line"`
	} `json:"source"`
	Message string `json:"msg"`
	Error   string `json:"error"`
}

type benchmarkFixtureMetrics struct {
	markdownBytes  int
	markdownFiles  int
	directives     int
	exampleGoFiles int
}

func TestParseGeneratedDocsConfig(t *testing.T) {
	tests := []struct {
		name     string
		docsRef  string
		expected generatedDocsConfig
	}{
		{
			name:    "defaults to functions without a return filter",
			docsRef: "pkg/rules",
			expected: generatedDocsConfig{
				path: "pkg/rules",
				kind: "func",
			},
		},
		{
			name:    "parses kind and multiple return filters",
			docsRef: "pkg/rules?kind=func&returns=govy.Rule,govy.RuleSet",
			expected: generatedDocsConfig{
				path:    "pkg/rules",
				kind:    "func",
				returns: []string{"govy.Rule", "govy.RuleSet"},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.expected, parseGeneratedDocsConfig(test.docsRef))
		})
	}
}

func TestFirstDocSentence(t *testing.T) {
	tests := []struct {
		name     string
		lines    []string
		expected string
	}{
		{
			name:     "ordinary sentence",
			lines:    []string{"Validates a value. Additional detail."},
			expected: "Validates a value.",
		},
		{
			name:     "doc link",
			lines:    []string{"Uses [jsonpath.Path]. Additional detail."},
			expected: "Uses [jsonpath.Path].",
		},
		{
			name:     "known abbreviation",
			lines:    []string{"Handles e.g. URLs. Additional detail."},
			expected: "Handles e.g. URLs.",
		},
		{
			name:     "decimal number",
			lines:    []string{"Version 1.2 is supported. Additional detail."},
			expected: "Version 1.2 is supported.",
		},
		{
			name:     "no terminal period",
			lines:    []string{"No terminal period"},
			expected: "No terminal period",
		},
		{
			name:     "URL",
			lines:    []string{"See https://example.com/docs. Additional detail."},
			expected: "See https://example.com/docs.",
		},
		{
			name:     "Unicode",
			lines:    []string{"Value 🧪 validates. Additional detail."},
			expected: "Value 🧪 validates.",
		},
		{
			name:     "blank second paragraph",
			lines:    []string{"First paragraph without a period", "", "Second paragraph."},
			expected: "First paragraph without a period",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			comments := make([]*ast.Comment, 0, len(test.lines))
			for _, line := range test.lines {
				comments = append(comments, &ast.Comment{Text: "// " + line})
			}
			doc := &ast.CommentGroup{List: comments}
			assert.Equal(t, test.expected, firstDocSentence(doc))
		})
	}
}

func TestRenderGeneratedDocs(t *testing.T) {
	root := testdataRoot(t)
	expected := "- `Alpha` - Alpha uses [jsonpath.Path].\n" +
		"- `Middle` - Middle handles e.g. values.\n" +
		"- `Zulu` - Zulu validates a value.\n"

	actual := renderGeneratedDocs(
		root,
		"generateddocs?kind=func&returns=govy.Rule,govy.RuleSet",
	)
	assert.Equal(t, expected, actual)
	assert.Equal(t, actual, renderGeneratedDocs(
		root,
		"generateddocs?kind=func&returns=govy.Rule,govy.RuleSet",
	))
}

func TestReplaceGeneratedDocs(t *testing.T) {
	root := testdataRoot(t)
	input := readTestFile(t, filepath.Join(root, "markdown", "generated-docs-input.md"))
	expected := readTestFile(t, filepath.Join(root, "golden", "generated-docs.md"))

	actual := replaceGeneratedDocs(root, input, "catalog.md")
	assert.Equal(t, expected, actual)
	assert.Equal(t, actual, replaceGeneratedDocs(root, actual, "catalog.md"))

	t.Run("region ending at EOF", func(t *testing.T) {
		input := "[//]: # (docs: generateddocs?kind=func&returns=govy.RuleSet)\n" +
			"stale\n" +
			"[//]: # (end-docs)"
		expected := "[//]: # (docs: generateddocs?kind=func&returns=govy.RuleSet)\n\n" +
			"- `Alpha` - Alpha uses [jsonpath.Path].\n\n" +
			"[//]: # (end-docs)"
		assert.Equal(t, expected, replaceGeneratedDocs(root, input, "catalog.md"))
	})

	t.Run("zero matches", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, filepath.Join(root, "empty", "ignored_test.go"), "package empty\n", 0o644)
		input := "[//]: # (docs: empty?kind=func&returns=govy.Rule)\n" +
			"stale\n" +
			"[//]: # (end-docs)\n"
		expected := "[//]: # (docs: empty?kind=func&returns=govy.Rule)\n\n\n\n" +
			"[//]: # (end-docs)\n"
		assert.Equal(t, expected, replaceGeneratedDocs(root, input, "empty.md"))
	})
}

func TestReadEmbeddedExample(t *testing.T) {
	root := testdataRoot(t)
	tests := []struct {
		name       string
		exampleRef string
		expected   string
	}{
		{
			name:       "full file",
			exampleRef: "examples/full.go",
			expected:   readTestFile(t, filepath.Join(root, "examples", "full.go")),
		},
		{
			name:       "named function",
			exampleRef: "examples/named.go#ExampleNamed",
			expected: "// ExampleNamed demonstrates named extraction.\n" +
				"func ExampleNamed() {\n" +
				"\tprintln(\"named\")\n" +
				"}",
		},
		{
			name:       "unique bare function",
			exampleRef: "ExampleUnique",
			expected: "// ExampleUnique demonstrates bare lookup.\n" +
				"func ExampleUnique() {\n" +
				"\tprintln(\"unique\")\n" +
				"}",
		},
		{
			name:       "named function without comments",
			exampleRef: "examples/named.go#ExampleNamed?comments=false",
			expected:   "func ExampleNamed() {\n\tprintln(\"named\")\n}",
		},
		{
			name:       "unique bare function without comments",
			exampleRef: "ExampleUnique?comments=false",
			expected:   "func ExampleUnique() {\n\tprintln(\"unique\")\n}",
		},
		{
			name:       "full file without comments",
			exampleRef: "examples/named.go?comments=false",
			expected: "package examples\n\n" +
				"func ExampleNamed() {\n\tprintln(\"named\")\n}\n\n" +
				"func ignored() {}\n",
		},
		{
			name:       "explicit comments",
			exampleRef: "examples/named.go#ExampleNamed?comments=true",
			expected: "// ExampleNamed demonstrates named extraction.\n" +
				"func ExampleNamed() {\n\tprintln(\"named\")\n}",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.expected, readEmbeddedExample(root, test.exampleRef))
		})
	}
}

func TestReplaceEmbeddedExamples(t *testing.T) {
	root := testdataRoot(t)
	resolver := newEmbeddedExampleResolver(root)
	input := readTestFile(t, filepath.Join(root, "markdown", "embedded-input.md"))
	expected := readTestFile(t, filepath.Join(root, "golden", "embedded.md"))

	actual := replaceEmbeddedExamples(resolver, input, "examples.md")
	assert.Equal(t, expected, actual)
	assert.Equal(t, actual, replaceEmbeddedExamples(resolver, actual, "examples.md"))
}

func TestMarkdownTransformersWithoutDirectives(t *testing.T) {
	root := t.TempDir()
	resolver := newEmbeddedExampleResolver(root)
	input := strings.Repeat("Markdown without generator directives.\n", 100)
	tests := []struct {
		name      string
		transform func(string) string
	}{
		{
			name: "embedded examples",
			transform: func(markdown string) string {
				return replaceEmbeddedExamples(resolver, markdown, "plain.md")
			},
		},
		{
			name: "generated docs",
			transform: func(markdown string) string {
				return replaceGeneratedDocs(root, markdown, "plain.md")
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var actual string
			allocations := testing.AllocsPerRun(100, func() {
				actual = test.transform(input)
			})
			assert.Equal(t, input, actual)
			assert.Equal(t, float64(0), allocations)
		})
	}
}

func TestReadEmbeddedExamplePrunesNonSourceDirectories(t *testing.T) {
	root := t.TempDir()
	included := "// ExampleSearchable demonstrates nested source lookup.\n" +
		"func ExampleSearchable() {\n" +
		"\tprintln(\"included\")\n" +
		"}"
	writeTestFile(
		t,
		filepath.Join(root, "source", "packages", "build", "example_test.go"),
		"package nested\n\n"+included+"\n",
		0o644,
	)

	excludedDirs := []string{
		".git", ".hg", ".svn", ".worktrees",
		"vendor", "node_modules",
		"bin", "build", "dist", "out", "target",
	}
	for _, dir := range excludedDirs {
		source := "package ignored\n\nfunc ExampleSearchable() { panic(\"ignored\") }\n"
		if dir == ".git" {
			source = "package ignored\n\nfunc ExampleSearchable("
		}
		writeTestFile(t, filepath.Join(root, dir, "example_test.go"), source, 0o644)
	}

	assert.Equal(t, included, readEmbeddedExample(root, "ExampleSearchable"))
}

func TestEmbeddedExampleResolverCachesParsedFiles(t *testing.T) {
	withComments := "// ExampleCached demonstrates resolver caching.\n" +
		"func ExampleCached() {\n" +
		"\tprintln(\"cached\")\n" +
		"}"
	withoutComments := "func ExampleCached() {\n\tprintln(\"cached\")\n}"
	tests := []struct {
		name       string
		firstQuery string
		firstWant  string
	}{
		{name: "comments first", firstWant: withComments},
		{name: "comments removed first", firstQuery: "?comments=false", firstWant: withoutComments},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "cached", "example_test.go")
			writeTestFile(t, path, "package cached\n\n"+withComments+"\n", 0o644)
			resolver := newEmbeddedExampleResolver(root)
			assert.Equal(t, test.firstWant, resolver.read("ExampleCached"+test.firstQuery))
			writeTestFile(t, path, "package cached\n\nfunc ExampleCached(", 0o644)

			assert.Equal(t, withComments, resolver.read("cached/example_test.go#ExampleCached"))
			assert.Equal(t, withoutComments, resolver.read("cached/example_test.go#ExampleCached?comments=false"))
			assert.Equal(t, withComments, resolver.read("ExampleCached?comments=true"))
			assert.Equal(t, withoutComments, resolver.read("ExampleCached?comments=false"))
			assert.Equal(t, "package cached\n\n"+withComments+"\n", resolver.read("cached/example_test.go"))
			assert.Equal(
				t,
				"package cached\n\n"+withoutComments+"\n",
				resolver.read("cached/example_test.go?comments=false"),
			)
		})
	}
}

func TestEmbedExamples(t *testing.T) {
	root := testdataRoot(t)
	workspace := t.TempDir()
	input := readTestFile(t, filepath.Join(root, "markdown", "embedded-input.md"))
	expected := readTestFile(t, filepath.Join(root, "golden", "embedded.md"))

	explicitPath := filepath.Join(workspace, "single document.md")
	docsDir := filepath.Join(workspace, "docs with spaces")
	nestedPath := filepath.Join(docsDir, "nested", "nested.md")
	executablePath := filepath.Join(docsDir, "executable.md")
	ignoredPath := filepath.Join(docsDir, "ignored.txt")
	writeTestFile(t, explicitPath, input, 0o600)
	writeTestFile(t, nestedPath, input, 0o644)
	writeTestFile(t, executablePath, input, 0o755)
	writeTestFile(t, ignoredPath, input, 0o644)

	embedExamples(root, []string{explicitPath, docsDir})

	for path, mode := range map[string]os.FileMode{
		explicitPath:   0o600,
		nestedPath:     0o644,
		executablePath: 0o755,
	} {
		assert.Equal(t, expected, readTestFile(t, path))
		info, err := os.Stat(path)
		assert.Require(t, assert.NoError(t, err))
		assert.Equal(t, mode, info.Mode().Perm())
	}
	assert.Equal(t, input, readTestFile(t, ignoredPath))

	embedExamples(root, []string{explicitPath, docsDir})
	for _, path := range []string{explicitPath, nestedPath, executablePath} {
		assert.Equal(t, expected, readTestFile(t, path))
	}
}

func TestDocextractorFatalErrors(t *testing.T) {
	t.Run("missing constructor documentation", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, "rules", "missing.go")
		writeTestFile(t, path, "package rules\n\nfunc Missing() govy.Rule[string] { panic(\"fixture\") }\n", 0o644)

		entry := runFatalHelper(
			t,
			"render-docs",
			root,
			"rules?kind=func&returns=govy.Rule",
		)
		assert.Equal(
			t,
			"Exported function \"Missing\" in \""+path+"\" is missing documentation",
			entry.Message,
		)
	})

	t.Run("missing bare example", func(t *testing.T) {
		entry := runFatalHelper(t, "read-example", t.TempDir(), "ExampleMissing")
		assert.Equal(
			t,
			"Function \"ExampleMissing\" was not found in example_test.go files",
			entry.Message,
		)
	})

	t.Run("ambiguous bare example", func(t *testing.T) {
		root := t.TempDir()
		for _, dir := range []string{"zulu", "alpha"} {
			writeTestFile(
				t,
				filepath.Join(root, dir, "example_test.go"),
				"package "+dir+"\n\nfunc ExampleDuplicate() {}\n",
				0o644,
			)
		}

		entry := runFatalHelper(t, "read-example", root, "ExampleDuplicate")
		assert.Equal(
			t,
			"Function \"ExampleDuplicate\" is ambiguous across example_test.go files: "+
				filepath.Join(root, "alpha", "example_test.go")+", "+
				filepath.Join(root, "zulu", "example_test.go"),
			entry.Message,
		)
	})

	t.Run("deterministic bare example parse error", func(t *testing.T) {
		root := t.TempDir()
		for _, dir := range []string{"zulu", "alpha"} {
			writeTestFile(
				t,
				filepath.Join(root, dir, "example_test.go"),
				"package "+dir+"\n\nfunc ExampleBroken(",
				0o644,
			)
		}

		entry := runFatalHelper(t, "read-example", root, "ExampleMissing")
		alphaPath := filepath.Join(root, "alpha", "example_test.go")
		assert.Equal(t, "Failed to parse embedded example source \""+alphaPath+"\"", entry.Message)
		assert.True(t, strings.HasPrefix(entry.Error, alphaPath+":"))
	})

	t.Run("malformed embed directive", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, filepath.Join(root, "source.go"), "package fixture\n", 0o644)
		markdownPath := filepath.Join(root, "malformed.md")
		writeTestFile(
			t,
			markdownPath,
			"[//]: # (embed: source.go\n\n```go\nstale\n```\n",
			0o644,
		)

		entry := runFatalHelper(t, "embed-file", root, markdownPath)
		assert.Equal(
			t,
			"Malformed embed directive \"[//]: # (embed: source.go\" in \""+markdownPath+"\"",
			entry.Message,
		)
	})

	t.Run("missing Go fence", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, filepath.Join(root, "source.go"), "package fixture\n", 0o644)
		markdownPath := filepath.Join(root, "missing-fence.md")
		writeTestFile(t, markdownPath, "[//]: # (embed: source.go)\n\nNo code block.\n", 0o644)

		entry := runFatalHelper(t, "embed-file", root, markdownPath)
		assert.Equal(
			t,
			"Embed directive \"source.go\" in \""+markdownPath+"\" is missing a Go code block",
			entry.Message,
		)
	})

	t.Run("unterminated Go fence", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, filepath.Join(root, "source.go"), "package fixture\n", 0o644)
		markdownPath := filepath.Join(root, "unterminated.md")
		writeTestFile(t, markdownPath, "[//]: # (embed: source.go)\n\n```go\nstale\n", 0o644)

		entry := runFatalHelper(t, "embed-file", root, markdownPath)
		assert.Equal(
			t,
			"Embed directive \"source.go\" in \""+markdownPath+"\" has an unterminated Go code block",
			entry.Message,
		)
	})

	t.Run("missing generated docs end marker", func(t *testing.T) {
		root := testdataRoot(t)
		markdownPath := filepath.Join(t.TempDir(), "missing-end.md")
		writeTestFile(
			t,
			markdownPath,
			"[//]: # (docs: generateddocs?kind=func&returns=govy.RuleSet)\nstale\n",
			0o644,
		)

		entry := runFatalHelper(t, "replace-docs-file", root, markdownPath)
		assert.Equal(
			t,
			"Docs directive \"generateddocs?kind=func&returns=govy.RuleSet\" in \""+
				markdownPath+"\" is missing \"[//]: # (end-docs)\"",
			entry.Message,
		)
	})

	t.Run("unsupported generated docs kind", func(t *testing.T) {
		root := testdataRoot(t)
		markdownPath := filepath.Join(t.TempDir(), "unsupported-kind.md")
		writeTestFile(
			t,
			markdownPath,
			"[//]: # (docs: generateddocs?kind=type)\nstale\n[//]: # (end-docs)\n",
			0o644,
		)

		entry := runFatalHelper(t, "replace-docs-file", root, markdownPath)
		assert.Equal(t, "Unsupported docs kind \"type\"", entry.Message)
	})
}

func TestDocextractorCLI(t *testing.T) {
	repoRoot := internal.FindModuleRoot()
	binaryPath := filepath.Join(t.TempDir(), "docextractor")
	// #nosec G204 -- the output path is created by the test.
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binaryPath, "./internal/cmd/docextractor")
	build.Dir = repoRoot
	buildOutput, err := build.CombinedOutput()
	if err != nil {
		t.Fatalf("failed to build docextractor: %v\n%s", err, buildOutput)
	}

	tests := []struct {
		name    string
		literal string
		message string
	}{
		{
			name:    "unkeyed template entry",
			literal: "[]any{upper}",
			message: "Template function entry must be a key-value pair",
		},
		{
			name:    "nonliteral template name",
			literal: "map[string]any{name: upper}",
			message: "Template function name must be a string literal",
		},
		{
			name:    "rune template name",
			literal: "map[rune]any{'x': upper}",
			message: "Template function name must be a string literal",
		},
		{
			name:    "inline template function",
			literal: "map[string]any{\"upper\": func(value string) string { return value }}",
			message: "Template function value must be a local function name",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/fixture\n\ngo 1.25.5\n", 0o644)
			writeTestFile(
				t,
				filepath.Join(root, "internal", "messagetemplates", "functions.go"),
				"package messagetemplates\n\nvar templateFunctions = "+test.literal+"\n",
				0o644,
			)

			stdout, stderr, err := runCommand(t, binaryPath, root)
			assertExitCode(t, err)
			assert.Equal(t, "Running docextractor...\n", stdout)
			assert.Equal(t, test.message, decodeFatalLog(t, stderr).Message)
		})
	}

	t.Run("default mode remains idempotent", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/fixture\n\ngo 1.25.5\n", 0o644)
		writeTestFile(
			t,
			filepath.Join(root, "internal", "messagetemplates", "functions.go"),
			"package messagetemplates\n\n"+
				"var templateFunctions = map[string]any{\n\t\"upper\": upper,\n}\n\n"+
				"// upper transforms input.\nfunc upper(value string) string { return value }\n",
			0o644,
		)
		messageTemplatesPath := filepath.Join(root, "pkg", "govy", "message_templates.go")
		writeTestFile(
			t,
			messageTemplatesPath,
			"package govy\n\n// AddTemplateFunctions adds template functions.\n"+
				"func AddTemplateFunctions() {}\n",
			0o644,
		)
		expected := "package govy\n\n" +
			"// AddTemplateFunctions adds template functions.\n" +
			"// The following functions are made available for use in the templates:\n" +
			"//\n" +
			"// - 'upper' transforms input.\n" +
			"//\n" +
			"// Refer to the testable examples of [AddTemplateFunctions] for more details\n" +
			"// on each builtin function.\n" +
			"func AddTemplateFunctions() {}\n"

		stdout, stderr, err := runCommand(t, binaryPath, root)
		assert.Require(t, assert.NoError(t, err))
		assert.Equal(t, "Running docextractor...\n", stdout)
		assert.Equal(t, "", stderr)
		assert.Equal(t, expected, readTestFile(t, messageTemplatesPath))

		stdout, stderr, err = runCommand(t, binaryPath, root)
		assert.Require(t, assert.NoError(t, err))
		assert.Equal(t, "Running docextractor...\n", stdout)
		assert.Equal(t, "", stderr)
		assert.Equal(t, expected, readTestFile(t, messageTemplatesPath))
	})

	t.Run("embed preserves content between docs regions", func(t *testing.T) {
		tests := []struct {
			name      string
			firstEnd  string
			wantError bool
		}{
			{
				name:      "missing first end marker",
				wantError: true,
			},
			{
				name:     "separate complete regions",
				firstEnd: "[//]: # (end-docs)\n\n",
			},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				root := t.TempDir()
				writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/fixture\n\ngo 1.25.5\n", 0o644)
				source := "package fixture\n\n// Alpha returns alpha.\nfunc Alpha() string { return \"alpha\" }\n"
				writeTestFile(t, filepath.Join(root, "docs.go"), source, 0o644)
				markdownPath := filepath.Join(root, "document.md")
				input := "# Document\n\n" +
					markdownWithEmbeddedBody("docs.go#Alpha", "stale example") +
					"\n[//]: # (docs: docs.go)\n\nstale docs\n\n" +
					test.firstEnd +
					"Keep this paragraph.\n\n## Second region\n\n" +
					"[//]: # (docs: docs.go)\n\nstale docs\n\n[//]: # (end-docs)\n"
				writeTestFile(t, markdownPath, input, 0o644)

				stdout, stderr, err := runCommand(t, binaryPath, root, "embed", markdownPath)
				assert.Equal(t, "Running docextractor...\n", stdout)
				if test.wantError {
					assert.Equal(t, input, readTestFile(t, markdownPath))
					assertExitCode(t, err)
					entry := decodeFatalLog(t, stderr)
					assert.Equal(
						t,
						"Docs directive \"docs.go\" in \""+markdownPath+"\" is missing \"[//]: # (end-docs)\"",
						entry.Message,
					)
					return
				}
				assert.Require(t, assert.NoError(t, err))
				assert.Equal(t, "", stderr)
				expected := strings.ReplaceAll(input, "stale docs", "- `Alpha` - Alpha returns alpha.")
				expected = strings.ReplaceAll(
					expected,
					"stale example",
					"// Alpha returns alpha.\nfunc Alpha() string { return \"alpha\" }",
				)
				assert.Equal(t, expected, readTestFile(t, markdownPath))

				stdout, stderr, err = runCommand(t, binaryPath, root, "embed", markdownPath)
				assert.Require(t, assert.NoError(t, err))
				assert.Equal(t, "Running docextractor...\n", stdout)
				assert.Equal(t, "", stderr)
				assert.Equal(t, expected, readTestFile(t, markdownPath))
			})
		}
	})

	t.Run("embed removes comments without changing raw strings", func(t *testing.T) {
		literal := "`first\n\n}\n\n\n}\n// literal comment\n/* literal comment */`"
		function := "func ExampleLiteral() string {\n\treturn " + literal + "\n}"
		source := "package fixture\n\n// ExampleLiteral returns a raw string.\n" +
			"func ExampleLiteral() string {\n\treturn " + literal + "\n\t// This comment is outside the literal.\n}\n"
		tests := []struct {
			name     string
			ref      string
			expected string
		}{
			{
				name:     "whole file",
				ref:      "source.go?comments=false",
				expected: "package fixture\n\n" + function,
			},
			{
				name:     "named function",
				ref:      "source.go#ExampleLiteral?comments=false",
				expected: function,
			},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				root := t.TempDir()
				writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/fixture\n\ngo 1.25.5\n", 0o644)
				writeTestFile(t, filepath.Join(root, "source.go"), source, 0o644)
				markdownPath := filepath.Join(root, "document.md")
				writeTestFile(t, markdownPath, markdownWithEmbeddedBody(test.ref, "stale"), 0o644)

				stdout, stderr, err := runCommand(t, binaryPath, root, "embed", markdownPath)
				assert.Require(t, assert.NoError(t, err))
				assert.Equal(t, "Running docextractor...\n", stdout)
				assert.Equal(t, "", stderr)
				assert.Equal(t, markdownWithEmbeddedBody(test.ref, test.expected), readTestFile(t, markdownPath))
			})
		}
	})

	t.Run("embed requires paths", func(t *testing.T) {
		stdout, stderr, err := runCommand(t, binaryPath, repoRoot, "embed")
		assertExitCode(t, err)
		assert.Equal(t, "Running docextractor...\n", stdout)
		entry := decodeFatalLog(t, stderr)
		assert.Equal(t, "No Markdown files provided for example embedding", entry.Message)
	})

	t.Run("unknown subcommand", func(t *testing.T) {
		stdout, stderr, err := runCommand(t, binaryPath, repoRoot, "unknown")
		assertExitCode(t, err)
		assert.Equal(t, "Running docextractor...\n", stdout)
		entry := decodeFatalLog(t, stderr)
		assert.Equal(t, "Unknown docextractor command \"unknown\"", entry.Message)
	})
}

func TestEmbedExamplesScript(t *testing.T) {
	repoRoot := internal.FindModuleRoot()
	scriptPath := filepath.Join(repoRoot, "scripts", "embed-examples-in-markdown.bash")

	t.Run("no arguments", func(t *testing.T) {
		stdout, stderr, err := runCommand(t, scriptPath, repoRoot)
		assertExitCode(t, err)
		assert.Equal(t, "Usage: "+scriptPath+" <MARKDOWN_PATH>...\n", stdout)
		assert.Equal(t, "", stderr)
	})

	t.Run("multiple paths including spaces", func(t *testing.T) {
		workspace := t.TempDir()
		refs := []string{
			"pkg/govy/example_test.go#ExampleNew",
			"pkg/govy/example_test.go#ExampleValidator_WithName",
		}
		paths := []string{
			filepath.Join(workspace, "first document.md"),
			filepath.Join(workspace, "second document.md"),
		}
		for i, path := range paths {
			writeTestFile(t, path, markdownWithEmbeddedBody(refs[i], "stale"), 0o644)
		}

		stdout, stderr, err := runCommand(t, scriptPath, repoRoot, paths...)
		assert.Require(t, assert.NoError(t, err))
		assert.Equal(t, "Running docextractor...\n", stdout)
		assert.Equal(t, "", stderr)
		for i, path := range paths {
			example := readEmbeddedExample(repoRoot, refs[i])
			assert.Equal(t, markdownWithEmbeddedBody(refs[i], example), readTestFile(t, path))
		}
	})

	t.Run("generator failure is propagated", func(t *testing.T) {
		missingPath := filepath.Join(t.TempDir(), "missing.md")
		stdout, stderr, err := runCommand(t, scriptPath, repoRoot, missingPath)
		assertExitCode(t, err)
		assert.Equal(t, "Running docextractor...\n", stdout)
		entry := decodeGoRunFatalLog(t, stderr)
		assert.Equal(t, "Failed to stat path \""+missingPath+"\"", entry.Message)
		assert.Equal(t, "stat "+missingPath+": no such file or directory", entry.Error)
	})
}

func BenchmarkEmbedExamples(b *testing.B) {
	repoRoot := internal.FindModuleRoot()
	paths, expected, metrics := copyBenchmarkMarkdownFixture(b, repoRoot)

	for b.Loop() {
		embedExamples(repoRoot, paths)
	}

	for path, contents := range expected {
		actual, err := os.ReadFile(path)
		if err != nil {
			b.Fatalf("failed to read benchmark output %q: %v", path, err)
		}
		if string(actual) != contents {
			b.Fatalf("benchmark changed Markdown file %q", path)
		}
	}
	b.ReportMetric(float64(metrics.markdownBytes), "markdown-bytes/op")
	b.ReportMetric(float64(metrics.markdownFiles), "markdown-files/op")
	b.ReportMetric(float64(metrics.directives), "directives/op")
	b.ReportMetric(float64(metrics.exampleGoFiles), "example-files/op")
}

func TestDocextractorFatalHelper(t *testing.T) {
	if os.Getenv(fatalHelperEnv) != "1" {
		return
	}

	root := os.Getenv("GOVY_DOCEXTRACTOR_ROOT")
	target := os.Getenv("GOVY_DOCEXTRACTOR_TARGET")
	switch os.Getenv("GOVY_DOCEXTRACTOR_MODE") {
	case "parse-config":
		parseGeneratedDocsConfig(target)
	case "render-docs":
		renderGeneratedDocs(root, target)
	case "read-example":
		readEmbeddedExample(root, target)
	case "embed-file":
		embedExamplesInMarkdown(newEmbeddedExampleResolver(root), target)
	case "replace-docs-file":
		contents, err := os.ReadFile(target) // #nosec G703 -- the parent test supplies this fixture path.
		if err != nil {
			t.Fatal(err)
		}
		replaceGeneratedDocs(root, string(contents), target)
	default:
		t.Fatalf("unknown helper mode %q", os.Getenv("GOVY_DOCEXTRACTOR_MODE"))
	}
	t.Fatal("fatal helper returned without exiting")
}

func runFatalHelper(t *testing.T, mode, root, target string) fatalLog {
	t.Helper()
	// #nosec G204,G702 -- os.Args[0] is the current test binary.
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDocextractorFatalHelper$")
	cmd.Env = append(
		os.Environ(),
		fatalHelperEnv+"=1",
		"GOVY_DOCEXTRACTOR_MODE="+mode,
		"GOVY_DOCEXTRACTOR_ROOT="+root,
		"GOVY_DOCEXTRACTOR_TARGET="+target,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	assertExitCode(t, err)
	assert.Equal(t, "", stdout.String())
	return decodeFatalLog(t, stderr.String())
}

func decodeFatalLog(t *testing.T, output string) fatalLog {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(output))
	decoder.DisallowUnknownFields()
	var entry fatalLog
	assert.Require(t, assert.NoError(t, decoder.Decode(&entry)))
	assert.True(t, entry.Time != "")
	assert.Equal(t, "ERROR", entry.Level)
	assert.True(t, entry.Source.Function != "")
	assert.True(t, entry.Source.File != "")
	assert.True(t, entry.Source.Line > 0)
	assert.True(t, entry.Message != "")
	var extra any
	assert.Require(t, assert.True(t, errors.Is(decoder.Decode(&extra), io.EOF)))
	return entry
}

func decodeGoRunFatalLog(t *testing.T, output string) fatalLog {
	t.Helper()
	const trailer = "exit status 1\n"
	assert.Require(t, assert.True(t, strings.HasSuffix(output, trailer)))
	return decodeFatalLog(t, strings.TrimSuffix(output, trailer))
}

func assertExitCode(t *testing.T, err error) {
	t.Helper()
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) {
		t.Fatalf("expected exit code 1, got error %v", err)
	}
	assert.Equal(t, 1, exitError.ExitCode())
}

func runCommand(t *testing.T, name, dir string, args ...string) (stdoutText, stderrText string, err error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...) // #nosec G204 -- arguments are controlled by tests.
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	return stdout.String(), stderr.String(), err
}

func testdataRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("testdata")
	assert.Require(t, assert.NoError(t, err))
	return root
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	contents, err := os.ReadFile(path)
	assert.Require(t, assert.NoError(t, err))
	return string(contents)
}

func writeTestFile(t *testing.T, path, contents string, mode os.FileMode) {
	t.Helper()
	assert.Require(t, assert.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750)))
	assert.Require(t, assert.NoError(t, os.WriteFile(path, []byte(contents), mode)))
	assert.Require(t, assert.NoError(t, os.Chmod(path, mode)))
}

func markdownWithEmbeddedBody(ref, body string) string {
	return "[//]: # (embed: " + ref + ")\n\n```go\n" + body + "\n```\n"
}

func copyBenchmarkMarkdownFixture(
	b *testing.B,
	repoRoot string,
) (paths []string, expected map[string]string, metrics benchmarkFixtureMetrics) {
	b.Helper()
	workspace := b.TempDir()
	expected = make(map[string]string)

	readAndCopy := func(source, destination string) {
		contents, err := os.ReadFile(source)
		if err != nil {
			b.Fatalf("failed to read benchmark input %q: %v", source, err)
		}
		if err = os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
			b.Fatalf("failed to create benchmark directory for %q: %v", destination, err)
		}
		// #nosec G703 -- destination is under b.TempDir.
		if err = os.WriteFile(
			destination,
			contents,
			0o600,
		); err != nil {
			b.Fatalf("failed to write benchmark input %q: %v", destination, err)
		}
		text := string(contents)
		expected[destination] = text
		metrics.markdownBytes += len(contents)
		metrics.markdownFiles++
		metrics.directives += strings.Count(text, "[//]: # (embed: ")
		metrics.directives += strings.Count(text, "[//]: # (docs: ")
	}

	readAndCopy(
		filepath.Join(repoRoot, "README.md"),
		filepath.Join(workspace, "README.md"),
	)
	sourceSkillDir := filepath.Join(repoRoot, ".agents", "skills", "govy")
	destinationSkillDir := filepath.Join(workspace, ".agents", "skills", "govy")
	if err := filepath.WalkDir(sourceSkillDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || filepath.Ext(path) != ".md" {
			return nil
		}
		relativePath, err := filepath.Rel(sourceSkillDir, path)
		if err != nil {
			return err
		}
		readAndCopy(path, filepath.Join(destinationSkillDir, relativePath))
		return nil
	}); err != nil {
		b.Fatalf("failed to copy benchmark skill fixture: %v", err)
	}

	if err := filepath.WalkDir(repoRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != repoRoot && skipExampleSearchDir(repoRoot, path) {
				return fs.SkipDir
			}
			return nil
		}
		if filepath.Base(path) == "example_test.go" {
			metrics.exampleGoFiles++
		}
		return nil
	}); err != nil {
		b.Fatalf("failed to count benchmark example files: %v", err)
	}
	return []string{
		filepath.Join(workspace, "README.md"),
		destinationSkillDir,
	}, expected, metrics
}
