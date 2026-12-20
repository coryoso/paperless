package decide

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"paperless/internal/config"
)

// MaxQuestions is how many questions the model reads in one pass.
const MaxQuestions = 16

// The model uses about 2 GB while loaded, so it only stays for a batch of scans.
const idleTimeout = 5 * time.Minute

type Option struct{ Key, Description string }

// Question asks for exactly one of its options.
type Question struct {
	Instructions string
	Options      []Option
}

// MarshalJSON keeps the options in their given order, which a map would not.
func (q Question) MarshalJSON() ([]byte, error) {
	var out bytes.Buffer
	instructions, err := json.Marshal(q.Instructions)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(&out, `{"type":"choice","instructions":%s,"criteria":{`, instructions)
	for i, option := range q.Options {
		key, err := json.Marshal(option.Key)
		if err != nil {
			return nil, err
		}
		description, err := json.Marshal(option.Description)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out.WriteByte(',')
		}
		fmt.Fprintf(&out, "%s:%s", key, description)
	}
	out.WriteString("}}")
	return out.Bytes(), nil
}

type Answer struct {
	Choice        string             `json:"choice"`
	Probabilities map[string]float64 `json:"probabilities"`
}

// Ask answers up to MaxQuestions about one text, in order.
func Ask(ctx context.Context, cfg config.Config, state string, questions []Question) ([]Answer, error) {
	if err := Available(cfg); err != nil {
		return nil, err
	}
	if len(questions) == 0 || len(questions) > MaxQuestions {
		return nil, fmt.Errorf("ask between 1 and %d questions", MaxQuestions)
	}
	endpoint := strings.TrimRight(cfg.Labels.Endpoint, "/")
	if endpoint == "" {
		var release func()
		var err error
		if endpoint, release, err = shared.acquire(ctx, cfg); err != nil {
			return nil, err
		}
		defer release()
	}
	named := map[string]Question{}
	for i, question := range questions {
		named[fmt.Sprintf("q%02d", i)] = question
	}
	body, err := json.Marshal(map[string]any{"state": state, "questions": named})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/v1/systemone", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("decision model request: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("decision model returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data[:min(len(data), 300)])))
	}
	var result struct {
		Answers map[string]Answer `json:"answers"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("invalid decision: %w", err)
	}
	answers := make([]Answer, len(questions))
	for i, question := range questions {
		answer := result.Answers[fmt.Sprintf("q%02d", i)]
		known := false
		for _, option := range question.Options {
			known = known || option.Key == answer.Choice
		}
		if !known {
			return nil, fmt.Errorf("decision model left question %d unanswered", i+1)
		}
		answers[i] = answer
	}
	return answers, nil
}

// server is a child process on a private loopback port. It starts with the first
// question and stops when it is idle or Paperless exits.
type server struct {
	mu       sync.Mutex
	cmd      *exec.Cmd
	exited   chan struct{}
	binary   string
	endpoint string
	users    int
	idle     *time.Timer
}

var shared server

// Stop ends the model server, if one is running.
func Stop() {
	shared.mu.Lock()
	defer shared.mu.Unlock()
	shared.stop()
}

func (s *server) stop() {
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	if s.cmd == nil {
		return
	}
	_ = s.cmd.Process.Signal(os.Interrupt)
	select {
	case <-s.exited:
	case <-time.After(5 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.exited
	}
	s.cmd = nil
}

func (s *server) acquire(ctx context.Context, cfg config.Config) (string, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd != nil {
		select {
		case <-s.exited:
			s.cmd = nil
		default:
			if s.binary != binary(cfg) && s.users == 0 {
				s.stop()
			}
		}
	}
	if s.cmd == nil {
		if err := s.start(ctx, cfg); err != nil {
			return "", nil, err
		}
	}
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	s.users++
	return s.endpoint, s.release, nil
}

func (s *server) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users--
	if s.users > 0 {
		return
	}
	s.idle = time.AfterFunc(idleTimeout, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.users == 0 {
			s.stop()
		}
	})
}

func (s *server) start(ctx context.Context, cfg config.Config) error {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("reserve a local port: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		return err
	}
	logPath := filepath.Join(parent(cfg), "server.log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	// A question and its document must fit in one batch.
	cmd := exec.Command(binary(cfg), "-m", model(cfg), "--host", "127.0.0.1", "--port", strconv.Itoa(port),
		"-c", "8192", "-b", "8192", "-ub", "8192", "-np", "1", "-ngl", "99")
	cmd.Dir = parent(cfg)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", ModelName, err)
	}
	s.cmd, s.binary, s.endpoint, s.exited = cmd, binary(cfg), "http://127.0.0.1:"+strconv.Itoa(port), make(chan struct{})
	go func(exited chan struct{}) { _ = cmd.Wait(); close(exited) }(s.exited)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.exited:
			s.cmd = nil
			return fmt.Errorf("%s stopped while loading; see %s", ModelName, logPath)
		case <-ctx.Done():
			s.stop()
			return errors.Join(fmt.Errorf("%s did not become ready; see %s", ModelName, logPath), ctx.Err())
		case <-ticker.C:
			if ready(ctx, s.endpoint) {
				return nil
			}
		}
	}
}

func ready(ctx context.Context, endpoint string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
