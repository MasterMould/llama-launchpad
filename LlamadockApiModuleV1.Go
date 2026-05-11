package api

import (
    "encoding/json"
    "fmt"
    "log"
    "net/http"
    "strings"
    "sync"
    "time"

    "llamadock/internal/discovery"
    "llamadock/internal/runtime"
)

type Server struct {
    Runtime   *runtime.Manager
    Discovery *discovery.Discovery

    clients map[chan string]bool
    mu      sync.Mutex
}

func New(runtimeManager *runtime.Manager, discoveryService *discovery.Discovery) *Server {
    s := &Server{
        Runtime:   runtimeManager,
        Discovery: discoveryService,
        clients:   make(map[chan string]bool),
    }

    go s.eventLoop()

    return s
}

func (s *Server) Routes() http.Handler {
    mux := http.NewServeMux()

    mux.HandleFunc("/", s.handleIndex)

    mux.HandleFunc("/api/models", s.handleModels)
    mux.HandleFunc("/api/models/rescan", s.handleRescan)

    mux.HandleFunc("/api/runtime", s.handleRuntimeList)
    mux.HandleFunc("/api/runtime/start", s.handleRuntimeStart)
    mux.HandleFunc("/api/runtime/stop/", s.handleRuntimeStop)
    mux.HandleFunc("/api/runtime/logs/", s.handleRuntimeLogs)

    mux.HandleFunc("/events", s.handleEvents)

    return loggingMiddleware(mux)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
    html := `
    <html>
    <head>
        <title>llama.dock</title>

        <script src="https://unpkg.com/htmx.org@1.9.12"></script>

        <style>
            body {
                background: #0f1115;
                color: #e5e7eb;
                font-family: sans-serif;
                padding: 2rem;
            }

            .card {
                background: #1b1f27;
                border-radius: 14px;
                padding: 1rem;
                margin-bottom: 1rem;
            }

            button {
                background: #3b82f6;
                color: white;
                border: none;
                padding: 0.7rem 1rem;
                border-radius: 10px;
                cursor: pointer;
            }

            pre {
                background: #111827;
                padding: 1rem;
                border-radius: 12px;
                overflow-x: auto;
            }
        </style>
    </head>

    <body>
        <h1>llama.dock</h1>

        <div class="card">
            <h2>Model Discovery</h2>

            <button 
                hx-post="/api/models/rescan"
                hx-trigger="click"
                hx-swap="none">
                Rescan Models
            </button>

            <div 
                hx-get="/api/models"
                hx-trigger="load, every 5s"
                hx-target="#models"
                hx-swap="innerHTML">
            </div>

            <div id="models"></div>
        </div>

        <div class="card">
            <h2>Runtime Status</h2>

            <div 
                hx-get="/api/runtime"
                hx-trigger="load, every 2s"
                hx-target="#runtime"
                hx-swap="innerHTML">
            </div>

            <div id="runtime"></div>
        </div>

        <div class="card">
            <h2>Live Events</h2>
            <pre id="events"></pre>
        </div>

        <script>
            const events = new EventSource('/events')
            const output = document.getElementById('events')

            events.onmessage = (e) => {
                output.textContent += e.data + '\n'
                output.scrollTop = output.scrollHeight
            }
        </script>
    </body>
    </html>
    `

    fmt.Fprint(w, html)
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
    models := s.Discovery.List()

    var html strings.Builder

    for _, model := range models {
        html.WriteString(fmt.Sprintf(`
        <div class="card">
            <strong>%s</strong><br>
            %s<br>
            %s | %s | %.2f GB
        </div>
        `,
            model.Name,
            model.Path,
            model.Parameters,
            model.Quantization,
            model.SizeGB,
        ))
    }

    fmt.Fprint(w, html.String())
}

func (s *Server) handleRescan(w http.ResponseWriter, r *http.Request) {
    if r.Method != http.MethodPost {
        http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
        return
    }

    err := s.Discovery.Scan()
    if err != nil {
        http.Error(w, err.Error(), http.StatusInternalServerError)
        return
    }

    writeJSON(w, map[string]string{
        "status": "rescanned",
    })
}

func (s *Server) handleRuntimeList(w http.ResponseWriter, r *http.Request) {
    runtimes := s.Runtime.List()

    var html strings.Builder

    for _, rt := range runtimes {
        html.WriteString(fmt.Sprintf(`
        <div class="card">
            <strong>%s</strong><br>
            Status: %s<br>
            PID: %d<br>
            Port: %d<br>
            Uptime: %s
        </div>
        `,
            rt.ID,
            rt.Status,
            rt.PID,
            rt.Config.Port,
            time.Since(rt.StartedAt).Round(time.Second),
        ))
    }

    fmt.Fprint(w, html.String())
}

func (s *Server) handleRuntimeStart(w http.ResponseWriter, r *http.Request) {
    if r.Method != http.MethodPost {
        http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
        return
    }

    var cfg runtime.LaunchConfig

    if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
        http.Error(w, err.Error(), http.StatusBadRequest)
        return
    }

    rt, err := s.Runtime.Start(cfg)
    if err != nil {
        http.Error(w, err.Error(), http.StatusInternalServerError)
        return
    }

    s.broadcast(fmt.Sprintf("runtime started: %s", rt.ID))

    writeJSON(w, rt)
}

func (s *Server) handleRuntimeStop(w http.ResponseWriter, r *http.Request) {
    if r.Method != http.MethodPost {
        http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
        return
    }

    id := strings.TrimPrefix(r.URL.Path, "/api/runtime/stop/")

    err := s.Runtime.Stop(id)
    if err != nil {
        http.Error(w, err.Error(), http.StatusNotFound)
        return
    }

    s.broadcast(fmt.Sprintf("runtime stopped: %s", id))

    writeJSON(w, map[string]string{
        "status": "stopped",
        "id":     id,
    })
}

func (s *Server) handleRuntimeLogs(w http.ResponseWriter, r *http.Request) {
    id := strings.TrimPrefix(r.URL.Path, "/api/runtime/logs/")

    logs := s.Runtime.Logs(id)

    writeJSON(w, map[string]interface{}{
        "id":   id,
        "logs": logs,
    })
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
    w.Header().Set("Content-Type", "text/event-stream")
    w.Header().Set("Cache-Control", "no-cache")
    w.Header().Set("Connection", "keep-alive")

    client := make(chan string)

    s.mu.Lock()
    s.clients[client] = true
    s.mu.Unlock()

    defer func() {
        s.mu.Lock()
        delete(s.clients, client)
        s.mu.Unlock()
    }()

    notify := r.Context().Done()

    for {
        select {
        case <-notify:
            return

        case msg := <-client:
            fmt.Fprintf(w, "data: %s\n\n", msg)

            if flusher, ok := w.(http.Flusher); ok {
                flusher.Flush()
            }
        }
    }
}

func (s *Server) eventLoop() {
    for event := range s.Discovery.Events {
        payload, _ := json.Marshal(event.Payload)

        msg := fmt.Sprintf("[%s] %s", event.Type, string(payload))

        s.broadcast(msg)
    }
}

func (s *Server) broadcast(message string) {
    s.mu.Lock()
    defer s.mu.Unlock()

    for client := range s.clients {
        select {
        case client <- message:
        default:
        }
    }
}

func writeJSON(w http.ResponseWriter, value interface{}) {
    w.Header().Set("Content-Type", "application/json")

    err := json.NewEncoder(w).Encode(value)
    if err != nil {
        http.Error(w, err.Error(), http.StatusInternalServerError)
    }
}

func loggingMiddleware(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        started := time.Now()

        next.ServeHTTP(w, r)

        log.Printf(
            "%s %s %s",
            r.Method,
            r.URL.Path,
            time.Since(started),
        )
    })
}
