// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package output provides output formatting for THE GAUNTLETS CLI.
// Multiple formats supported: table, json, yaml for different use cases.
package output

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// Format represents the output format type.
type Format string

const (
	// FormatTable renders data as human-readable tables.
	FormatTable Format = "table"
	// FormatJSON renders data as JSON.
	FormatJSON Format = "json"
	// FormatYAML renders data as YAML.
	FormatYAML Format = "yaml"
	// FormatWide renders extended table with more columns.
	FormatWide Format = "wide"
)

// ParseFormat parses a format string.
func ParseFormat(s string) (Format, error) {
	switch strings.ToLower(s) {
	case "table", "":
		return FormatTable, nil
	case "json":
		return FormatJSON, nil
	case "yaml", "yml":
		return FormatYAML, nil
	case "wide":
		return FormatWide, nil
	default:
		return FormatTable, fmt.Errorf("unknown format: %s (valid: table, json, yaml, wide)", s)
	}
}

// Writer handles output formatting and writing.
type Writer struct {
	out    io.Writer
	errOut io.Writer
	format Format
	color  bool
}

// Out returns the underlying output writer.
func (w *Writer) Out() io.Writer {
	return w.out
}

// NewWriter creates a new Writer with default settings.
func NewWriter() *Writer {
	return &Writer{
		out:    os.Stdout,
		errOut: os.Stderr,
		format: FormatTable,
		color:  IsTerminal(),
	}
}

// SetOutput sets the output writer.
func (w *Writer) SetOutput(out io.Writer) *Writer {
	w.out = out
	return w
}

// SetErrorOutput sets the error output writer.
func (w *Writer) SetErrorOutput(errOut io.Writer) *Writer {
	w.errOut = errOut
	return w
}

// SetFormat sets the output format.
func (w *Writer) SetFormat(format Format) *Writer {
	w.format = format
	return w
}

// SetColor enables or disables color output.
func (w *Writer) SetColor(color bool) *Writer {
	w.color = color
	return w
}

// Format returns the current format.
func (w *Writer) Format() Format {
	return w.format
}

// Color returns whether color is enabled.
func (w *Writer) Color() bool {
	return w.color
}

// Write writes formatted output based on the current format.
func (w *Writer) Write(data interface{}) error {
	switch w.format {
	case FormatJSON:
		return w.WriteJSON(data)
	case FormatYAML:
		return w.WriteYAML(data)
	default:
		// For table format, data should implement TableWriter
		if tw, ok := data.(TableWriter); ok {
			return w.WriteTable(tw)
		}
		// Fallback to JSON for complex types
		return w.WriteJSON(data)
	}
}

// WriteJSON writes data as JSON.
func (w *Writer) WriteJSON(data interface{}) error {
	encoder := json.NewEncoder(w.out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(data)
}

// WriteYAML writes data as YAML.
func (w *Writer) WriteYAML(data interface{}) error {
	encoder := yaml.NewEncoder(w.out)
	encoder.SetIndent(2)
	defer encoder.Close()
	return encoder.Encode(data)
}

// WriteTable writes data as a formatted table.
func (w *Writer) WriteTable(tw TableWriter) error {
	table := NewTable(w.out).SetColor(w.color)
	tw.WriteTable(table, w.format == FormatWide)
	table.Render()
	return nil
}

// WriteString writes a plain string.
func (w *Writer) WriteString(s string) error {
	_, err := fmt.Fprint(w.out, s)
	return err
}

// WriteStringln writes a string with newline.
func (w *Writer) WriteStringln(s string) error {
	_, err := fmt.Fprintln(w.out, s)
	return err
}

// WriteError writes an error message.
func (w *Writer) WriteError(format string, args ...interface{}) {
	msg := printableLines(fmt.Sprintf(format, args...))
	if w.color {
		msg = ColorRed + "Error: " + ColorReset + msg
	} else {
		msg = "Error: " + msg
	}
	fmt.Fprintln(w.errOut, msg)
}

// WriteWarning writes a warning message.
func (w *Writer) WriteWarning(format string, args ...interface{}) {
	msg := printableLines(fmt.Sprintf(format, args...))
	if w.color {
		msg = ColorYellow + "Warning: " + ColorReset + msg
	} else {
		msg = "Warning: " + msg
	}
	fmt.Fprintln(w.errOut, msg)
}

// WriteSuccess writes a success message.
func (w *Writer) WriteSuccess(format string, args ...interface{}) {
	msg := printableLines(fmt.Sprintf(format, args...))
	if w.color {
		msg = ColorGreen + msg + ColorReset
	}
	fmt.Fprintln(w.out, msg)
}

// WriteInfo writes an info message.
func (w *Writer) WriteInfo(format string, args ...interface{}) {
	msg := printableLines(fmt.Sprintf(format, args...))
	if w.color {
		msg = ColorCyan + msg + ColorReset
	}
	fmt.Fprintln(w.out, msg)
}

// TableWriter is implemented by types that can render themselves as tables.
type TableWriter interface {
	WriteTable(t *Table, wide bool)
}

// StatusOutput represents a status that can be colorized.
type StatusOutput struct {
	Status string
}

// Colorize returns the status with appropriate color.
func (s StatusOutput) Colorize(color bool) string {
	if !color {
		return s.Status
	}
	switch strings.ToLower(s.Status) {
	case "running", "healthy", "active", "success", "ok":
		return ColorGreen + s.Status + ColorReset
	case "stopped", "error", "failed", "unhealthy":
		return ColorRed + s.Status + ColorReset
	case "pending", "starting", "stopping", "warning":
		return ColorYellow + s.Status + ColorReset
	case "frozen":
		return ColorCyan + s.Status + ColorReset
	default:
		return s.Status
	}
}
