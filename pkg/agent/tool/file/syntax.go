package file

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"path/filepath"
	"strings"

	"github.com/gni/loop/pkg/domain/diagnostic"
	"github.com/gni/loop/pkg/domain/evidence"
	domaintool "github.com/gni/loop/pkg/domain/tool"
)

// ValidateSyntax inspects modified file content for syntax errors using standard
// library parsers. It returns an actionable warning string if errors are detected,
// or an empty string if syntax is valid or the file type is unhandled.
func ValidateSyntax(filename string, data []byte) string {
	_, warning := inspectSyntax(filename, data)
	return warning
}

func inspectSyntax(filename string, data []byte) ([]evidence.Diagnostic, string) {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".go":
		fset := token.NewFileSet()
		// Parse with SkipObjectResolution for speed; we only validate syntax grammar.
		if _, err := parser.ParseFile(fset, filepath.Base(filename), data, parser.SkipObjectResolution); err != nil {
			var diagnostics []evidence.Diagnostic
			var parseErrors scanner.ErrorList
			if errors.As(err, &parseErrors) {
				for _, entry := range parseErrors {
					diagnostics = append(diagnostics, evidence.Diagnostic{Severity: "error", Message: entry.Msg, Line: entry.Pos.Line, Column: entry.Pos.Column})
					if len(diagnostics) == 8 {
						break
					}
				}
			} else {
				diagnostics = append(diagnostics, evidence.Diagnostic{Severity: "error", Message: err.Error()})
			}
			return diagnostics, fmt.Sprintf("\n\n[Syntax Warning: Go syntax error detected in %s:\n%v\nPlease review and correct syntax before proceeding.]", filepath.Base(filename), err)
		}
	case ".json":
		jsonData := bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
		if !json.Valid(jsonData) {
			var value json.RawMessage
			parseErr := json.Unmarshal(jsonData, &value)
			d := evidence.Diagnostic{Severity: "error", Message: "Invalid JSON syntax"}
			var syntaxErr *json.SyntaxError
			if errors.As(parseErr, &syntaxErr) {
				offset := min(max(0, int(syntaxErr.Offset)-1), len(jsonData))
				d.Message = syntaxErr.Error()
				d.Line = bytes.Count(jsonData[:offset], []byte{'\n'}) + 1
				d.Column = offset - bytes.LastIndexByte(jsonData[:offset], '\n')
			}
			return []evidence.Diagnostic{d}, fmt.Sprintf("\n\n[Syntax Warning: Invalid JSON syntax detected in %s. Please ensure valid JSON formatting.]", filepath.Base(filename))
		}
	}

	return nil, ""
}

func inspectCandidate(ctx domaintool.AgentContext, filename string, data []byte, observed *evidence.Record) (string, error) {
	observed.Revision = fmt.Sprintf("%x", sha256.Sum256(data))
	diagnostics, warning := inspectSyntax(filename, data)
	observed.Diagnostics = diagnostics
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == ".go" || ext == ".json" {
		status := evidence.Passed
		if len(diagnostics) > 0 {
			status = evidence.Failed
		}
		observed.Checks = []evidence.Check{{Kind: "syntax", Target: filename, Status: status}}
	}
	if settings, ok := ctx.(domaintool.SyntaxValidationSettings); ok && settings.IsStrictSyntaxEnabled() && len(diagnostics) > 0 {
		unchanged := false
		observed.Changed = &unchanged
		return warning, &diagnostic.Error{Code: diagnostic.SyntaxInvalid, Target: filename, Line: diagnostics[0].Line, Cause: fmt.Errorf("syntax rejected before saving %s: %s", filepath.Base(filename), diagnostics[0].Message)}
	}
	return warning, nil
}
