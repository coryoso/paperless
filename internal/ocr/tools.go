package ocr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
)

// qpdf exits with 3 when it wrote a valid file but had to warn about, and
// usually repair, its input. Exit status 2 means it failed.
const qpdfExitWarnings = 3

// commandStdout runs a tool whose output is parsed. Warnings on stderr must
// never be mistaken for document content, so they only appear in errors.
func commandStdout(ctx context.Context, name string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s failed: %w: %s", name, err, toolMessage(stderr.Bytes()))
	}
	return stdout.String(), nil
}

// RunQPDF runs qpdf with args followed by the output path. Success with
// warnings is accepted, and logged, as long as qpdf produced a file.
func RunQPDF(ctx context.Context, output string, args ...string) error {
	args = append(append([]string(nil), args...), output)
	combined, err := exec.CommandContext(ctx, "qpdf", args...).CombinedOutput()
	if err == nil {
		return nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == qpdfExitWarnings {
		if info, statErr := os.Stat(output); statErr == nil && info.Mode().IsRegular() && info.Size() > 0 {
			slog.Warn("qpdf succeeded with warnings", "output", output, "warnings", toolMessage(combined))
			return nil
		}
	}
	return fmt.Errorf("qpdf failed: %w: %s", err, toolMessage(combined))
}

// toolMessage bounds tool output for logs and errors: a damaged PDF can
// trigger a warning for every object it contains.
func toolMessage(output []byte) string {
	const limit = 4096
	message := strings.TrimSpace(string(output))
	if len(message) > limit {
		message = strings.ToValidUTF8(message[:limit], "") + "… (truncated)"
	}
	return message
}
