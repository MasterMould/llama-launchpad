package discovery

import (
    "crypto/sha1"
    "encoding/hex"
    "fmt"
    "io/fs"
    "os"
    "path/filepath"
    "regexp"
    "strconv"
    "strings"
    "sync"
    "time"

    "github.com/fsnotify/fsnotify"
)

type Model struct {
    ID           string    `json:"id"`
    Name         string    `json:"name"`
    Path         string    `json:"path"`
    Family       string    `json:"family"`
    Quantization string    `json:"quantization"`
    Parameters   string    `json:"parameters"`
    Architecture string    `json:"architecture"`
    SizeBytes    int64     `json:"size_bytes"`
    SizeGB       float64   `json:"size_gb"`
    DiscoveredAt time.Time `json:"discovered_at"`
}

type Event struct {
    Type    string      `json:"type"`
    Payload interface{} `json:"payload"`
}

type Discovery struct {
    ScanPaths []string

    models map[string]Model

    watcher *fsnotify.Watcher

    Events chan Event

    mu sync.RWMutex
}

func New(scanPaths []string) (*Discovery, error) {
    watcher, err := fsnotify.NewWatcher()
    if err != nil {
        return nil, err
    }

    d := &Discovery{
        ScanPaths: scanPaths,
        models:    make(map[string]Model),
        watcher:   watcher,
        Events:    make(chan Event, 32),
    }

    return d, nil
}

func DefaultPaths() []string {
    home, err := os.UserHomeDir()
    if err != nil {
        return []string{"./models"}
    }

    return []string{
        filepath.Join(home, "Downloads"),
        filepath.Join(home, "models"),
        filepath.Join(home, "AI", "models"),
    }
}

func (d *Discovery) Scan() error {
    for _, root := range d.ScanPaths {
        root = expandHome(root)

        if _, err := os.Stat(root); err != nil {
            continue
        }

        err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
            if err != nil {
                return nil
            }

            if entry.IsDir() {
                return nil
            }

            if !strings.HasSuffix(strings.ToLower(path), ".gguf") {
                return nil
            }

            model, err := d.parseModel(path)
            if err != nil {
                return nil
            }

            d.mu.Lock()
            _, exists := d.models[model.ID]
            d.models[model.ID] = model
            d.mu.Unlock()

            if !exists {
                d.Events <- Event{
                    Type:    "model.discovered",
                    Payload: model,
                }
            }

            return nil
        })

        if err != nil {
            return err
        }
    }

    return nil
}

func (d *Discovery) Watch() error {
    for _, root := range d.ScanPaths {
        root = expandHome(root)

        if _, err := os.Stat(root); err != nil {
            continue
        }

        filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
            if err != nil {
                return nil
            }

            if entry.IsDir() {
                d.watcher.Add(path)
            }

            return nil
        })
    }

    go d.loop()

    return nil
}

func (d *Discovery) loop() {
    for {
        select {
        case event, ok := <-d.watcher.Events:
            if !ok {
                return
            }

            if event.Op&fsnotify.Create == fsnotify.Create {
                if strings.HasSuffix(strings.ToLower(event.Name), ".gguf") {
                    model, err := d.parseModel(event.Name)
                    if err != nil {
                        continue
                    }

                    d.mu.Lock()
                    d.models[model.ID] = model
                    d.mu.Unlock()

                    d.Events <- Event{
                        Type:    "model.discovered",
                        Payload: model,
                    }
                }
            }

            if event.Op&fsnotify.Remove == fsnotify.Remove {
                id := hash(event.Name)

                d.mu.Lock()
                model, exists := d.models[id]
                delete(d.models, id)
                d.mu.Unlock()

                if exists {
                    d.Events <- Event{
                        Type:    "model.removed",
                        Payload: model,
                    }
                }
            }

        case err, ok := <-d.watcher.Errors:
            if !ok {
                return
            }

            d.Events <- Event{
                Type:    "watcher.error",
                Payload: err.Error(),
            }
        }
    }
}

func (d *Discovery) List() []Model {
    d.mu.RLock()
    defer d.mu.RUnlock()

    result := []Model{}

    for _, model := range d.models {
        result = append(result, model)
    }

    return result
}

func (d *Discovery) parseModel(path string) (Model, error) {
    stat, err := os.Stat(path)
    if err != nil {
        return Model{}, err
    }

    filename := filepath.Base(path)
    lower := strings.ToLower(filename)

    family := detectFamily(lower)
    quant := detectQuantization(filename)
    params := detectParameters(filename)
    arch := detectArchitecture(lower)

    name := strings.TrimSuffix(filename, filepath.Ext(filename))

    model := Model{
        ID:           hash(path),
        Name:         name,
        Path:         path,
        Family:       family,
        Quantization: quant,
        Parameters:   params,
        Architecture: arch,
        SizeBytes:    stat.Size(),
        SizeGB:       float64(stat.Size()) / (1024 * 1024 * 1024),
        DiscoveredAt: time.Now(),
    }

    return model, nil
}

func detectFamily(name string) string {
    families := map[string]string{
        "mistral":   "Mistral",
        "llama":     "Llama",
        "qwen":      "Qwen",
        "deepseek":  "DeepSeek",
        "gemma":     "Gemma",
        "phi":       "Phi",
        "tinyllama": "TinyLlama",
        "yi":        "Yi",
    }

    for key, value := range families {
        if strings.Contains(name, key) {
            return value
        }
    }

    return "Unknown"
}

func detectQuantization(name string) string {
    patterns := []string{
        `Q[0-9]_K_[A-Z]`,
        `Q[0-9]_0`,
        `Q[0-9]_1`,
        `IQ[0-9]_[A-Z]`,
        `F16`,
        `BF16`,
    }

    for _, pattern := range patterns {
        re := regexp.MustCompile(pattern)
        match := re.FindString(name)

        if match != "" {
            return match
        }
    }

    return "Unknown"
}

func detectParameters(name string) string {
    re := regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?B)`)

    match := re.FindStringSubmatch(strings.ToUpper(name))
    if len(match) > 1 {
        return match[1]
    }

    return "Unknown"
}

func detectArchitecture(name string) string {
    if strings.Contains(name, "moe") {
        return "MoE"
    }

    return "Dense"
}

func expandHome(path string) string {
    if strings.HasPrefix(path, "~/") {
        home, err := os.UserHomeDir()
        if err == nil {
            return filepath.Join(home, path[2:])
        }
    }

    return path
}

func hash(value string) string {
    h := sha1.Sum([]byte(value))
    return hex.EncodeToString(h[:])[:12]
}

func HumanSize(bytes int64) string {
    gb := float64(bytes) / (1024 * 1024 * 1024)

    if gb >= 1 {
        return fmt.Sprintf("%.2f GB", gb)
    }

    mb := float64(bytes) / (1024 * 1024)
    return fmt.Sprintf("%.2f MB", mb)
}

func SuggestedContext(model Model) int {
    switch {
    case strings.Contains(model.Parameters, "70B"):
        return 4096

    case strings.Contains(model.Parameters, "14B"):
        return 8192

    case strings.Contains(model.Parameters, "7B"):
        return 8192

    case strings.Contains(model.Parameters, "3B"):
        return 16384

    default:
        return 4096
    }
}

func SuggestedGPULayers(model Model) int {
    quant := strings.ToUpper(model.Quantization)

    switch {
    case strings.Contains(quant, "Q2"):
        return 999

    case strings.Contains(quant, "Q3"):
        return 999

    case strings.Contains(quant, "Q4"):
        return 999

    case strings.Contains(quant, "Q5"):
        return 999

    case strings.Contains(quant, "Q8"):
        return 50

    case strings.Contains(quant, "F16"):
        return 20

    default:
        return 0
    }
}

func SuggestedThreads() int {
    cpu := os.Getenv("LLAMADOCK_THREADS")

    if cpu != "" {
        parsed, err := strconv.Atoi(cpu)
        if err == nil {
            return parsed
        }
    }

    return max(4, min(16, runtimeCPUCount()))
}

func runtimeCPUCount() int {
    return len(strings.Fields(strings.TrimSpace(readProcCPUInfo())))
}

func readProcCPUInfo() string {
    data, err := os.ReadFile("/proc/cpuinfo")
    if err != nil {
        return "cpu"
    }

    return string(data)
}

func min(a, b int) int {
    if a < b {
        return a
    }

    return b
}

func max(a, b int) int {
    if a > b {
        return a
    }

    return b
}
