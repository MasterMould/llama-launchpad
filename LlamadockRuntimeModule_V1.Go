package main

import (
    "bufio"
    "context"
    "encoding/json"
    "fmt"
    "log"
    "net/http"
    "os"
    "os/exec"
    "strconv"
    "strings"
    "sync"
    "time"
)

type LaunchConfig struct {
    ID        string `json:"id"`
    ModelPath string `json:"model_path"`

    Host string `json:"host"`
    Port int    `json:"port"`

    Threads  int `json:"threads"`
    Context  int `json:"context"`
    Batch    int `json:"batch"`
    GPULayer int `json:"gpu_layers"`

    FlashAttention bool `json:"flash_attention"`
    Mlock          bool `json:"mlock"`
    NoMMap         bool `json:"no_mmap"`
}

type Runtime struct {
    ID        string    `json:"id"`
    PID       int       `json:"pid"`
    Status    string    `json:"status"`
    StartedAt time.Time `json:"started_at"`

    Config LaunchConfig `json:"config"`

    Cmd    *exec.Cmd          `json:"-"`
    Cancel context.CancelFunc `json:"-"`

    Logs []string `json:"logs"`

    mu sync.Mutex
}

type RuntimeManager struct {
    runtimes map[string]*Runtime
    mu       sync.RWMutex

    LlamaServerPath string
}

func NewRuntimeManager(serverPath string) *RuntimeManager {
    return &RuntimeManager{
        runtimes:        make(map[string]*Runtime),
        LlamaServerPath: serverPath,
    }
}

func (rm *RuntimeManager) BuildArgs(cfg LaunchConfig) []string {
    args := []string{
        "-m", cfg.ModelPath,
        "--host", cfg.Host,
        "--port", strconv.Itoa(cfg.Port),
        "-t", strconv.Itoa(cfg.Threads),
        "-c", strconv.Itoa(cfg.Context),
        "-b", strconv.Itoa(cfg.Batch),
        "-ngl", strconv.Itoa(cfg.GPULayer),
    }

    if cfg.FlashAttention {
        args = append(args, "--flash-attn")
    }

    if cfg.Mlock {
        args = append(args, "--mlock")
    }

    if cfg.NoMMap {
        args = append(args, "--no-mmap")
    }

    return args
}

func (rm *RuntimeManager) Start(cfg LaunchConfig) (*Runtime, error) {
    ctx, cancel := context.WithCancel(context.Background())

    args := rm.BuildArgs(cfg)

    cmd := exec.CommandContext(ctx, rm.LlamaServerPath, args...)

    stdout, err := cmd.StdoutPipe()
    if err != nil {
        cancel()
        return nil, err
    }

    stderr, err := cmd.StderrPipe()
    if err != nil {
        cancel()
        return nil, err
    }

    runtime := &Runtime{
        ID:        cfg.ID,
        Status:    "starting",
        StartedAt: time.Now(),
        Config:    cfg,
        Cmd:       cmd,
        Cancel:    cancel,
        Logs:      []string{},
    }

    if err := cmd.Start(); err != nil {
        cancel()
        return nil, err
    }

    runtime.PID = cmd.Process.Pid
    runtime.Status = "running"

    rm.mu.Lock()
    rm.runtimes[runtime.ID] = runtime
    rm.mu.Unlock()

    go rm.captureLogs(runtime, stdout)
    go rm.captureLogs(runtime, stderr)

    go func() {
        err := cmd.Wait()

        runtime.mu.Lock()
        defer runtime.mu.Unlock()

        if err != nil {
            runtime.Status = "crashed"
            runtime.Logs = append(runtime.Logs, fmt.Sprintf("process exited: %v", err))
        } else {
            runtime.Status = "stopped"
        }
    }()

    return runtime, nil
}

func (rm *RuntimeManager) captureLogs(runtime *Runtime, pipe interface{ Read([]byte) (int, error) }) {
    scanner := bufio.NewScanner(pipe)

    for scanner.Scan() {
        line := scanner.Text()

        runtime.mu.Lock()

        runtime.Logs = append(runtime.Logs, line)

        if len(runtime.Logs) > 500 {
            runtime.Logs = runtime.Logs[len(runtime.Logs)-500:]
        }

        runtime.mu.Unlock()

        log.Printf("[%s] %s", runtime.ID, line)
    }
}

func (rm *RuntimeManager) Stop(id string) error {
    rm.mu.RLock()
    runtime, ok := rm.runtimes[id]
    rm.mu.RUnlock()

    if !ok {
        return fmt.Errorf("runtime not found")
    }

    runtime.Cancel()

    runtime.mu.Lock()
    runtime.Status = "stopped"
    runtime.mu.Unlock()

    return nil
}

func (rm *RuntimeManager) List() []*Runtime {
    rm.mu.RLock()
    defer rm.mu.RUnlock()

    result := []*Runtime{}

    for _, rt := range rm.runtimes {
        result = append(result, rt)
    }

    return result
}

func (rm *RuntimeManager) Logs(id string) []string {
    rm.mu.RLock()
    runtime, ok := rm.runtimes[id]
    rm.mu.RUnlock()

    if !ok {
        return []string{}
    }

    runtime.mu.Lock()
    defer runtime.mu.Unlock()

    copied := make([]string, len(runtime.Logs))
    copy(copied, runtime.Logs)

    return copied
}

func writeJSON(w http.ResponseWriter, data interface{}) {
    w.Header().Set("Content-Type", "application/json")
    json.NewEncoder(w).Encode(data)
}

func main() {
    llamaServer := os.Getenv("LLAMA_SERVER")

    if llamaServer == "" {
        llamaServer = "./server"
    }

    manager := NewRuntimeManager(llamaServer)

    http.HandleFunc("/api/runtime", func(w http.ResponseWriter, r *http.Request) {
        switch r.Method {
        case http.MethodGet:
            writeJSON(w, manager.List())
        default:
            http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
        }
    })

    http.HandleFunc("/api/runtime/start", func(w http.ResponseWriter, r *http.Request) {
        if r.Method != http.MethodPost {
            http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
            return
        }

        var cfg LaunchConfig

        if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
            http.Error(w, err.Error(), http.StatusBadRequest)
            return
        }

        if cfg.ID == "" {
            cfg.ID = fmt.Sprintf("runtime-%d", time.Now().Unix())
        }

        if cfg.Host == "" {
            cfg.Host = "0.0.0.0"
        }

        if cfg.Port == 0 {
            cfg.Port = 8080
        }

        runtime, err := manager.Start(cfg)
        if err != nil {
            http.Error(w, err.Error(), http.StatusInternalServerError)
            return
        }

        writeJSON(w, runtime)
    })

    http.HandleFunc("/api/runtime/stop/", func(w http.ResponseWriter, r *http.Request) {
        if r.Method != http.MethodPost {
            http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
            return
        }

        id := strings.TrimPrefix(r.URL.Path, "/api/runtime/stop/")

        if err := manager.Stop(id); err != nil {
            http.Error(w, err.Error(), http.StatusNotFound)
            return
        }

        writeJSON(w, map[string]string{
            "status": "stopped",
            "id":     id,
        })
    })

    http.HandleFunc("/api/runtime/logs/", func(w http.ResponseWriter, r *http.Request) {
        id := strings.TrimPrefix(r.URL.Path, "/api/runtime/logs/")

        logs := manager.Logs(id)

        writeJSON(w, map[string]interface{}{
            "id":   id,
            "logs": logs,
        })
    })

    http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
        html := `
        <html>
        <head>
            <title>llama.dock</title>
            <style>
                body {
                    background: #0f0f0f;
                    color: #e5e5e5;
                    font-family: sans-serif;
                    padding: 2rem;
                }

                .card {
                    background: #1b1b1b;
                    padding: 1rem;
                    border-radius: 12px;
                    margin-bottom: 1rem;
                }
            </style>
        </head>
        <body>
            <h1>llama.dock runtime module</h1>
            <p>Runtime API is online.</p>

            <div class="card">
                <h2>Endpoints</h2>
                <ul>
                    <li>GET /api/runtime</li>
                    <li>POST /api/runtime/start</li>
                    <li>POST /api/runtime/stop/{id}</li>
                    <li>GET /api/runtime/logs/{id}</li>
                </ul>
            </div>
        </body>
        </html>
        `

        fmt.Fprint(w, html)
    })

    log.Println("llama.dock runtime module listening on :3000")

    if err := http.ListenAndServe(":3000", nil); err != nil {
        log.Fatal(err)
    }
}
