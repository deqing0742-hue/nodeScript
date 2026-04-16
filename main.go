package main

import (
	"bufio"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

//go:embed static
var staticFiles embed.FS

type Script struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	WorkDir     string    `json:"work_dir"`
	ParamMode   string    `json:"param_mode"`
	Description string    `json:"description"`
	Content     string    `json:"content,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

type Task struct {
	ID         string     `json:"id"`
	ScriptID   string     `json:"script_id"`
	ScriptName string     `json:"script_name"`
	ScriptPath string     `json:"script_path"`
	WorkDir    string     `json:"work_dir"`
	ParamMode  string     `json:"param_mode"`
	Params     string     `json:"params"`
	Status     string     `json:"status"`
	PID        int        `json:"pid"`
	StartedAt  time.Time  `json:"started_at"`
	EndedAt    *time.Time `json:"ended_at,omitempty"`
	LogPath    string     `json:"log_path"`
	Error      string     `json:"error,omitempty"`
}

type scriptStore struct {
	mu      sync.RWMutex
	path    string
	scripts []Script
}

type taskStore struct {
	mu    sync.RWMutex
	path  string
	tasks []Task
}

type runningTask struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	taskID string
}

type app struct {
	scripts    *scriptStore
	tasks      *taskStore
	running    map[string]*runningTask
	runningMu  sync.RWMutex
	logDir     string
	codeDir    string
	idSequence atomic.Uint64
	workspace  string
}

type createScriptRequest struct {
	Name        string `json:"name"`
	Content     string `json:"content"`
	WorkDir     string `json:"work_dir"`
	ParamMode   string `json:"param_mode"`
	Description string `json:"description"`
}

type updateScriptRequest struct {
	Name        string `json:"name"`
	ParamMode   string `json:"param_mode"`
	Description string `json:"description"`
}

type runScriptRequest struct {
	Params string `json:"params"`
}

type apiError struct {
	Error string `json:"error"`
}

func main() {
	workspace, err := os.Getwd()
	if err != nil {
		log.Fatalf("getwd failed: %v", err)
	}

	dataDir := filepath.Join(workspace, "data")
	codeDir := filepath.Join(workspace, "nodeCode")
	logDir := filepath.Join(dataDir, "logs")
	if err := os.MkdirAll(codeDir, 0o755); err != nil {
		log.Fatalf("create code dir failed: %v", err)
	}
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		log.Fatalf("create data dir failed: %v", err)
	}

	app := &app{
		scripts:   &scriptStore{path: filepath.Join(dataDir, "scripts.json")},
		tasks:     &taskStore{path: filepath.Join(dataDir, "tasks.json")},
		running:   make(map[string]*runningTask),
		logDir:    logDir,
		codeDir:   codeDir,
		workspace: workspace,
	}

	if err := app.scripts.load(); err != nil {
		log.Fatalf("load scripts failed: %v", err)
	}
	if err := app.tasks.load(); err != nil {
		log.Fatalf("load tasks failed: %v", err)
	}
	app.bootstrapSequence()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/scripts", app.handleScripts)
	mux.HandleFunc("/api/scripts/", app.handleScriptAction)
	mux.HandleFunc("/api/tasks", app.handleTasks)
	mux.HandleFunc("/api/tasks/", app.handleTaskAction)
	mux.HandleFunc("/api/config", app.handleConfig)
	mux.HandleFunc("/", app.handleIndex)

	staticFS, err := fs.Sub(staticFiles, "static")
	if err != nil {
		log.Fatalf("sub static fs failed: %v", err)
	}
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))

	server := &http.Server{
		Addr:              ":8080",
		Handler:           withCORS(withJSONLogging(mux)),
		ReadHeaderTimeout: 5 * time.Second,
	}

	log.Println("server listening at http://127.0.0.1:8080")
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("listen failed: %v", err)
	}
}

func (a *app) bootstrapSequence() {
	var maxID uint64
	for _, script := range a.scripts.list() {
		if value := parseIDSequence(script.ID); value > maxID {
			maxID = value
		}
	}
	for _, task := range a.tasks.list() {
		if value := parseIDSequence(task.ID); value > maxID {
			maxID = value
		}
	}
	a.idSequence.Store(maxID)
}

func parseIDSequence(id string) uint64 {
	if len(id) < 2 {
		return 0
	}
	var num uint64
	for _, r := range id[1:] {
		if r < '0' || r > '9' {
			return 0
		}
		num = num*10 + uint64(r-'0')
	}
	return num
}

func (a *app) nextID(prefix string) string {
	return fmt.Sprintf("%s%06d", prefix, a.idSequence.Add(1))
}

func (s *scriptStore) load() error {
	return loadJSONFile(s.path, &s.scripts)
}

func (t *taskStore) load() error {
	return loadJSONFile(t.path, &t.tasks)
}

func loadJSONFile(path string, target any) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	return json.Unmarshal(data, target)
}

func saveJSONFile(path string, payload any) error {
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func (s *scriptStore) list() []Script {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Script, len(s.scripts))
	copy(out, s.scripts)
	return out
}

func (t *taskStore) list() []Task {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]Task, len(t.tasks))
	copy(out, t.tasks)
	return out
}

func (s *scriptStore) get(id string) (Script, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, item := range s.scripts {
		if item.ID == id {
			return item, true
		}
	}
	return Script{}, false
}

func (t *taskStore) get(id string) (Task, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, item := range t.tasks {
		if item.ID == id {
			return item, true
		}
	}
	return Task{}, false
}

func (s *scriptStore) add(script Script) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scripts = append([]Script{script}, s.scripts...)
	return saveJSONFile(s.path, s.scripts)
}

func (t *taskStore) add(task Task) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tasks = append([]Task{task}, t.tasks...)
	return saveJSONFile(t.path, t.tasks)
}

func (t *taskStore) update(task Task) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range t.tasks {
		if t.tasks[i].ID == task.ID {
			t.tasks[i] = task
			return saveJSONFile(t.path, t.tasks)
		}
	}
	return fmt.Errorf("task %s not found", task.ID)
}

func (s *scriptStore) update(script Script) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.scripts {
		if s.scripts[i].ID == script.ID {
			s.scripts[i] = script
			return saveJSONFile(s.path, s.scripts)
		}
	}
	return fmt.Errorf("script %s not found", script.ID)
}

func (s *scriptStore) delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.scripts {
		if s.scripts[i].ID == id {
			s.scripts = append(s.scripts[:i], s.scripts[i+1:]...)
			return saveJSONFile(s.path, s.scripts)
		}
	}
	return fmt.Errorf("script %s not found", id)
}

func (a *app) handleConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"param_modes": []map[string]string{
			{
				"value":       "none",
				"label":       "No Params",
				"description": "run without extra params",
			},
			{
				"value":       "json_string_arg",
				"label":       "JSON String Arg",
				"description": "pass the full JSON as the first cli argument",
			},
			{
				"value":       "key_value_flags",
				"label":       "Key Value Flags",
				"description": "convert JSON object into --key value args",
			},
			{
				"value":       "raw_json_stdin",
				"label":       "Raw JSON Stdin",
				"description": "write the JSON into process stdin",
			},
		},
	})
}

func (a *app) handleScripts(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"items": a.scripts.list()})
	case http.MethodPost:
		var req createScriptRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json body")
			return
		}
		script, err := a.createScript(req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, script)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (a *app) handleScriptAction(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/scripts/")
	parts := splitPath(path)
	if len(parts) == 0 {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	scriptID := parts[0]
	if len(parts) == 2 && parts[1] == "run" && r.Method == http.MethodPost {
		var req runScriptRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json body")
			return
		}
		task, err := a.startTask(scriptID, req.Params)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, task)
		return
	}
	if len(parts) == 2 && parts[1] == "content" && r.Method == http.MethodGet {
		a.handleGetScriptContent(w, scriptID)
		return
	}
	if len(parts) == 2 && parts[1] == "content" && r.Method == http.MethodPost {
		a.handleSaveScriptContent(w, r, scriptID)
		return
	}
	if len(parts) == 1 && r.Method == http.MethodPut {
		var req updateScriptRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json body")
			return
		}
		script, err := a.updateScript(scriptID, req)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, script)
		return
	}
	if len(parts) == 1 && r.Method == http.MethodDelete {
		if err := a.deleteScript(scriptID); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
		return
	}
	writeError(w, http.StatusNotFound, "not found")
}

func (a *app) handleTasks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": a.tasks.list()})
}

func (a *app) handleTaskAction(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/tasks/")
	parts := splitPath(path)
	if len(parts) == 0 {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	taskID := parts[0]
	if len(parts) == 2 && parts[1] == "logs" && r.Method == http.MethodGet {
		a.handleTaskLogs(w, taskID)
		return
	}
	if len(parts) == 2 && parts[1] == "stop" && r.Method == http.MethodPost {
		if err := a.stopTask(taskID); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "stopping"})
		return
	}
	if len(parts) == 2 && parts[1] == "rerun" && r.Method == http.MethodPost {
		task, err := a.rerunTask(taskID)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, task)
		return
	}
	writeError(w, http.StatusNotFound, "not found")
}

func (a *app) createScript(req createScriptRequest) (Script, error) {
	req.Name = strings.TrimSpace(req.Name)
	req.Content = strings.TrimSpace(req.Content)
	req.WorkDir = strings.TrimSpace(req.WorkDir)
	req.ParamMode = normalizeParamMode(req.ParamMode)
	req.Description = strings.TrimSpace(req.Description)

	if req.Name == "" {
		return Script{}, errors.New("name is required")
	}
	if req.Content == "" {
		return Script{}, errors.New("content is required")
	}

	if req.WorkDir == "" {
		req.WorkDir = a.workspace
	}

	workDir := req.WorkDir
	if !filepath.IsAbs(workDir) {
		workDir = filepath.Join(a.workspace, workDir)
	}

	workDir = filepath.Clean(workDir)

	info, err := os.Stat(workDir)
	if err != nil {
		return Script{}, fmt.Errorf("work_dir not found: %s", workDir)
	}
	if !info.IsDir() {
		return Script{}, fmt.Errorf("work_dir is not a directory: %s", workDir)
	}

	scriptID := a.nextID("s")
	scriptPath := filepath.Join(a.codeDir, scriptID+".js")

	if err := os.WriteFile(scriptPath, []byte(req.Content), 0o644); err != nil {
		return Script{}, fmt.Errorf("failed to save script: %w", err)
	}

	script := Script{
		ID:          scriptID,
		Name:        req.Name,
		WorkDir:     workDir,
		ParamMode:   req.ParamMode,
		Description: req.Description,
		CreatedAt:   time.Now(),
	}
	if err := a.scripts.add(script); err != nil {
		_ = os.Remove(scriptPath)
		return Script{}, err
	}
	return script, nil
}

func normalizeParamMode(mode string) string {
	switch strings.TrimSpace(mode) {
	case "", "none":
		return "none"
	case "json_string_arg", "key_value_flags", "raw_json_stdin":
		return mode
	default:
		return "json_string_arg"
	}
}

func (a *app) updateScript(id string, req updateScriptRequest) (Script, error) {
	script, ok := a.scripts.get(id)
	if !ok {
		return Script{}, errors.New("script not found")
	}
	req.Name = strings.TrimSpace(req.Name)
	req.ParamMode = normalizeParamMode(req.ParamMode)
	req.Description = strings.TrimSpace(req.Description)

	if req.Name == "" {
		return Script{}, errors.New("name is required")
	}

	script.Name = req.Name
	script.ParamMode = req.ParamMode
	script.Description = req.Description

	if err := a.scripts.update(script); err != nil {
		return Script{}, err
	}
	return script, nil
}

func (a *app) deleteScript(id string) error {
	scriptPath := filepath.Join(a.codeDir, id+".js")
	_ = os.Remove(scriptPath)
	return a.scripts.delete(id)
}

func (a *app) handleGetScriptContent(w http.ResponseWriter, scriptID string) {
	scriptPath := filepath.Join(a.codeDir, scriptID+".js")
	content, err := os.ReadFile(scriptPath)
	if err != nil {
		writeError(w, http.StatusNotFound, "script not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"content": string(content)})
}

func (a *app) handleSaveScriptContent(w http.ResponseWriter, r *http.Request, scriptID string) {
	var req struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}

	script, ok := a.scripts.get(scriptID)
	if !ok {
		writeError(w, http.StatusNotFound, "script not found")
		return
	}

	scriptPath := filepath.Join(a.codeDir, scriptID+".js")
	if err := os.WriteFile(scriptPath, []byte(req.Content), 0o644); err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("failed to save script: %v", err))
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "saved", "script_id": script.ID})
}

func (a *app) startTask(scriptID string, params string) (Task, error) {
	script, ok := a.scripts.get(scriptID)
	if !ok {
		return Task{}, errors.New("script not found")
	}
	args, stdinPayload, prettyParams, err := buildParams(script.ParamMode, params)
	if err != nil {
		return Task{}, err
	}

	scriptPath := filepath.Join(a.codeDir, scriptID+".js")

	task := Task{
		ID:         a.nextID("t"),
		ScriptID:   script.ID,
		ScriptName: script.Name,
		ScriptPath: scriptPath,
		WorkDir:    script.WorkDir,
		ParamMode:  script.ParamMode,
		Params:     prettyParams,
		Status:     "starting",
		StartedAt:  time.Now(),
		LogPath:    filepath.Join(a.logDir, fmt.Sprintf("%s-%s-%s.log", time.Now().Format("20060102-150405"), script.ID, script.NameSafe())),
	}
	if err := a.tasks.add(task); err != nil {
		return Task{}, err
	}
	if err := a.launchTask(task, args, stdinPayload); err != nil {
		task.Status = "failed"
		now := time.Now()
		task.EndedAt = &now
		task.Error = err.Error()
		_ = a.tasks.update(task)
		return Task{}, err
	}
	updated, _ := a.tasks.get(task.ID)
	return updated, nil
}

func (s Script) NameSafe() string {
	name := strings.ToLower(s.Name)
	name = strings.ReplaceAll(name, " ", "-")
	var b strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "task"
	}
	return b.String()
}

func buildParams(mode string, raw string) ([]string, string, string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "{}"
	}
	if mode == "none" {
		return nil, "", raw, nil
	}

	var payload any
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return nil, "", "", fmt.Errorf("params must be valid json: %w", err)
	}
	pretty, _ := json.MarshalIndent(payload, "", "  ")

	switch mode {
	case "json_string_arg":
		return []string{string(pretty)}, "", string(pretty), nil
	case "raw_json_stdin":
		return nil, string(pretty), string(pretty), nil
	case "key_value_flags":
		obj, ok := payload.(map[string]any)
		if !ok {
			return nil, "", "", errors.New("key_value_flags mode requires a json object")
		}
		args := make([]string, 0, len(obj)*2)
		for key, value := range obj {
			args = append(args, "--"+key)
			switch typed := value.(type) {
			case string:
				args = append(args, typed)
			default:
				bytes, _ := json.Marshal(typed)
				args = append(args, string(bytes))
			}
		}
		return args, "", string(pretty), nil
	default:
		return nil, "", string(pretty), nil
	}
}

func (a *app) launchTask(task Task, args []string, stdinPayload string) error {
	logFile, err := os.OpenFile(task.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmdArgs := append([]string{task.ScriptPath}, args...)
	cmd := exec.CommandContext(ctx, "node", cmdArgs...)
	cmd.Dir = task.WorkDir
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		_ = logFile.Close()
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		_ = logFile.Close()
		return err
	}
	if stdinPayload != "" {
		stdin, err := cmd.StdinPipe()
		if err != nil {
			cancel()
			_ = logFile.Close()
			return err
		}
		go func() {
			defer stdin.Close()
			_, _ = io.WriteString(stdin, stdinPayload)
		}()
	}

	if err := cmd.Start(); err != nil {
		cancel()
		_ = logFile.Close()
		return err
	}

	task.Status = "running"
	task.PID = cmd.Process.Pid
	if err := a.tasks.update(task); err != nil {
		cancel()
		_ = logFile.Close()
		return err
	}

	a.runningMu.Lock()
	a.running[task.ID] = &runningTask{cmd: cmd, cancel: cancel, taskID: task.ID}
	a.runningMu.Unlock()

	writePreface(logFile, task, cmdArgs, stdinPayload)

	go a.streamOutput("stdout", stdout, logFile)
	go a.streamOutput("stderr", stderr, logFile)
	go a.waitForTask(task.ID, cmd, cancel, logFile)
	return nil
}

func writePreface(logFile *os.File, task Task, cmdArgs []string, stdinPayload string) {
	lines := []string{
		fmt.Sprintf("[%s] task=%s script=%s", time.Now().Format(time.RFC3339), task.ID, task.ScriptName),
		fmt.Sprintf("[%s] command=node %s", time.Now().Format(time.RFC3339), strings.Join(quoteArgs(cmdArgs), " ")),
	}
	if stdinPayload != "" {
		lines = append(lines, fmt.Sprintf("[%s] stdin=%s", time.Now().Format(time.RFC3339), stdinPayload))
	}
	_, _ = io.WriteString(logFile, strings.Join(lines, "\n")+"\n")
}

func quoteArgs(args []string) []string {
	out := make([]string, len(args))
	for i, arg := range args {
		if strings.ContainsAny(arg, " \t\"") {
			out[i] = fmt.Sprintf("%q", arg)
			continue
		}
		out[i] = arg
	}
	return out
}

func (a *app) streamOutput(source string, reader io.Reader, logFile *os.File) {
	scanner := bufio.NewScanner(reader)
	buffer := make([]byte, 0, 64*1024)
	scanner.Buffer(buffer, 1024*1024)
	for scanner.Scan() {
		line := fmt.Sprintf("[%s] [%s] %s\n", time.Now().Format(time.RFC3339), source, scanner.Text())
		_, _ = io.WriteString(logFile, line)
	}
	if err := scanner.Err(); err != nil {
		_, _ = io.WriteString(logFile, fmt.Sprintf("[%s] [system] stream error: %v\n", time.Now().Format(time.RFC3339), err))
	}
}

func (a *app) waitForTask(taskID string, cmd *exec.Cmd, cancel context.CancelFunc, logFile *os.File) {
	err := cmd.Wait()
	cancel()
	_, _ = io.WriteString(logFile, fmt.Sprintf("[%s] [system] process exit: %v\n", time.Now().Format(time.RFC3339), err))
	_ = logFile.Close()

	task, ok := a.tasks.get(taskID)
	if !ok {
		return
	}
	now := time.Now()
	task.EndedAt = &now
	if err == nil {
		task.Status = "completed"
		task.Error = ""
	} else if task.Status == "stopping" {
		task.Status = "stopped"
		task.Error = ""
	} else {
		task.Status = "failed"
		task.Error = err.Error()
	}
	_ = a.tasks.update(task)

	a.runningMu.Lock()
	delete(a.running, taskID)
	a.runningMu.Unlock()
}

func (a *app) stopTask(taskID string) error {
	task, ok := a.tasks.get(taskID)
	if !ok {
		return errors.New("task not found")
	}
	if task.Status != "running" && task.Status != "starting" {
		return errors.New("task is not running")
	}

	a.runningMu.RLock()
	run, ok := a.running[taskID]
	a.runningMu.RUnlock()
	if !ok {
		return errors.New("running process not found")
	}

	task.Status = "stopping"
	if err := a.tasks.update(task); err != nil {
		return err
	}

	if run.cmd.Process == nil {
		run.cancel()
		return nil
	}
	if err := run.cmd.Process.Kill(); err != nil {
		return err
	}
	return nil
}

func (a *app) rerunTask(taskID string) (Task, error) {
	task, ok := a.tasks.get(taskID)
	if !ok {
		return Task{}, errors.New("task not found")
	}
	return a.startTask(task.ScriptID, task.Params)
}

func (a *app) handleTaskLogs(w http.ResponseWriter, taskID string) {
	task, ok := a.tasks.get(taskID)
	if !ok {
		writeError(w, http.StatusNotFound, "task not found")
		return
	}
	data, err := os.ReadFile(task.LogPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"task_id": task.ID,
		"log":     string(data),
	})
}

func (a *app) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	page, err := staticFiles.ReadFile("static/app.html")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(page)
}

func splitPath(path string) []string {
	path = strings.Trim(path, "/")
	if path == "" {
		return nil
	}
	return strings.Split(path, "/")
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, apiError{Error: message})
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PUT,DELETE,OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func withJSONLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		log.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(start))
	})
}
