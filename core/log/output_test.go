package log

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loggerWithOutput(output ...string) *defaultLoggerConfig {
	return &defaultLoggerConfig{level: "info", format: "json", output: output}
}

// firstJSONLine parses the first line of out as a JSON object.
func firstJSONLine(t *testing.T, out string) map[string]any {
	t.Helper()
	first, _, _ := strings.Cut(out, "\n")
	var entry map[string]any
	require.NoError(t, json.Unmarshal([]byte(first), &entry), "not a JSON log line: %q", first)
	return entry
}

func TestNew_StdoutIsConsole(t *testing.T) {
	out := captureStdout(t, func() {
		New(loggerWithOutput("stdout")).Info("hello")
	})
	assert.Contains(t, out, "hello", "LOG_OUTPUT=stdout used to drop every line")
}

func TestNew_UnknownLogOutputFallsBackToConsole(t *testing.T) {
	out := captureStdout(t, func() {
		New(loggerWithOutput("stdot")).Info("hello")
	})
	assert.Contains(t, out, "hello", "logs are never dropped for a mistyped output")
	assert.Contains(t, out, "LOG_OUTPUT value is not recognised; logging to console")
	assert.Contains(t, out, "stdot")
}

// inDirWithoutLogFile runs the test in a directory where app.log cannot be
// opened for writing. A directory of that name stands in for a read-only
// working directory, which root could still write to.
func inDirWithoutLogFile(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	require.NoError(t, os.Mkdir("app.log", 0o755))
}

func TestNew_FileOutputThatCannotBeOpenedFallsBackToConsole(t *testing.T) {
	inDirWithoutLogFile(t)

	out := captureStdout(t, func() {
		logger := New(loggerWithOutput("file"))
		logger.Info("hello")
		logger.Info("again")
	})

	assert.Contains(t, out, `"msg":"hello"`, "logs are never dropped for a log file that cannot be opened")
	assert.Contains(t, out, `"msg":"again"`)
	assert.Equal(t, 1, strings.Count(out, "LOG_OUTPUT file cannot be opened; logging to console"), "said once")
	warning := firstJSONLine(t, out)
	assert.Equal(t, "warn", warning["level"])
	assert.Equal(t, "log", warning["module"])
	assert.Equal(t, "app.log", warning["file"])
	assert.NotEmpty(t, warning["error"])
}

// With the console already asked for, the fallback does not write there twice.
func TestNew_FileOutputThatCannotBeOpenedKeepsTheOtherOutputs(t *testing.T) {
	inDirWithoutLogFile(t)

	out := captureStdout(t, func() {
		New(loggerWithOutput("console", "file")).Info("hello")
	})

	assert.Equal(t, 1, strings.Count(out, `"msg":"hello"`))
	assert.Equal(t, 1, strings.Count(out, "LOG_OUTPUT file cannot be opened; logging to console"))
}

func TestNew_FileOutputWritesAppLog(t *testing.T) {
	t.Chdir(t.TempDir())

	out := captureStdout(t, func() {
		New(loggerWithOutput("file")).Info("to-file")
	})

	assert.Empty(t, out, "the file alone was asked for")
	content, err := os.ReadFile("app.log")
	require.NoError(t, err)
	assert.Contains(t, string(content), `"msg":"to-file"`)
}

func TestNew_ConsoleIsWrittenOnce(t *testing.T) {
	out := captureStdout(t, func() {
		New(loggerWithOutput("console", "stdout", "nope")).Info("hello")
	})
	assert.Equal(t, 1, strings.Count(out, `"msg":"hello"`))
}

func TestNew_StderrOutput(t *testing.T) {
	old := os.Stderr
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = w
	New(loggerWithOutput("stderr")).Info("to-stderr")
	os.Stderr = old
	require.NoError(t, w.Close())
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	assert.Contains(t, buf.String(), "to-stderr")
}
