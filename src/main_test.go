package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// O binário de teste faz três papéis: os testes, o próprio llm (LLM_TEST=pasta) e o
// llama-server falso (quando chamado por um symlink com esse nome).
func TestMain(m *testing.M) {
	if d := os.Getenv("LLM_TEST"); d != "" {
		fakeEnv(d, os.Getenv("LLM_TEST_PORT"))
		if filepath.Base(os.Args[0]) == "llama-server" {
			fakeRouter()
		}
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeEnv(d, p string) {
	port, base = p, "http://127.0.0.1:"+p
	dir, drm = d, d+"/"
	ollamaAPI = "http://127.0.0.1:1"
	iniPath, logPath, pidPath = d+"/models.ini", d+"/logs/router.log", d+"/logs/router.pid"
}

func fakeRouter() {
	var mu sync.Mutex
	state := map[string]string{}
	for _, m := range readModels() {
		state[m.id] = "unloaded"
	}
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			var v struct{ Model string }
			json.Unmarshal(b, &v)
			state[v.Model] = "loaded"
		}
		var out []string
		for id, s := range state {
			out = append(out, fmt.Sprintf(`{"id":%q,"status":{"value":%q}}`, id, s))
		}
		fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(out, ","))
	})
	http.ListenAndServe("127.0.0.1:"+port, nil)
	os.Exit(1)
}

func put(t *testing.T, p, s string, mode os.FileMode) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(s), mode); err != nil {
		t.Fatal(err)
	}
}

func TestReadModels(t *testing.T) {
	fakeEnv(t.TempDir(), "1")
	put(t, iniPath, "[*]\n; vram: 9\nparallel = 1\n[a]\n; menu: rápido\n; vram: 6460\n[b]\n", 0o644)
	ms := readModels()
	if len(ms) != 2 || ms[0] != (model{"a", "rápido", 6460}) || ms[1] != (model{id: "b"}) {
		t.Fatalf("%+v", ms)
	}
}

func TestVRAMLeft(t *testing.T) {
	m := model{id: "a", vram: 6460}
	for _, c := range []struct {
		name        string
		m           model
		used, freed int
		state       string
		left        int
		ok          bool
	}{
		{"cabe", m, 800, 0, "", 916, true},
		{"desktop cheio", m, 2050, 0, "", -334, false},
		{"no limite", m, 1216, 0, "", 500, true},
		{"troca de modelo", m, 7000, 6000, "", 716, true},
		{"já carregado", m, 7800, 0, "loaded", 0, true},
		{"ajuste automático", model{id: "a"}, 7000, 0, "", 0, true},
	} {
		s := status{vramUsed: c.used, vramTotal: 8176, states: map[string]string{"a": c.state}}
		if left, ok := vramLeft(c.m, s, c.freed); left != c.left || ok != c.ok {
			t.Errorf("%s: sobra %d, ok %v", c.name, left, ok)
		}
	}
}

// term roda o llm de verdade dentro de um pseudoterminal.
type term struct {
	t   *testing.T
	f   *os.File
	mu  sync.Mutex
	out string
}

func setup(t *testing.T, usedMiB int) (d string, env []string) {
	d = t.TempDir()
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	p := fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	put(t, d+"/models.ini", "[a]\n; menu: um\n; vram: 6460\n[b]\n; menu: dois\n", 0o644)
	put(t, d+"/mem_info_vram_total", fmt.Sprint(8176<<20), 0o644)
	put(t, d+"/mem_info_vram_used", fmt.Sprint(usedMiB<<20), 0o644)
	// lê uma linha do teclado: se o painel ainda estivesse lendo, a tecla se perderia
	put(t, d+"/bin/harness", "#!/bin/sh\necho \"$@\" >> '"+d+"/calls'\necho HARNESS-ABERTO\nread x\necho \"li:$x\" >> '"+d+"/calls'\n", 0o755)
	if err := os.Symlink(self, d+"/bin/llama-server"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		fakeEnv(d, p)
		stopRouter()
	})
	return d, append(os.Environ(), "LLM_TEST="+d, "LLM_TEST_PORT="+p, "PATH="+d+"/bin:/usr/bin:/bin", "HOME="+d)
}

func start(t *testing.T, env []string, args ...string) *term {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skip(err)
	}
	var n, unlock int32
	ioctl(m.Fd(), syscall.TIOCSPTLCK, unsafe.Pointer(&unlock))
	ioctl(m.Fd(), syscall.TIOCGPTN, unsafe.Pointer(&n))
	size := [4]uint16{40, 140}
	ioctl(m.Fd(), syscall.TIOCSWINSZ, unsafe.Pointer(&size))
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(self, args...)
	c.Env, c.Stdin, c.Stdout, c.Stderr = env, s, s, s
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	s.Close()
	p := &term{t: t, f: m}
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := m.Read(b)
			p.mu.Lock()
			p.out += string(b[:n])
			p.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { c.Process.Kill(); c.Wait(); m.Close() })
	return p
}

// expect espera o texto aparecer e esquece o que veio até ele.
func (p *term) expect(s string) {
	p.t.Helper()
	for i := 0; i < 200; i++ {
		p.mu.Lock()
		if j := strings.Index(p.out, s); j >= 0 {
			p.out = p.out[j+len(s):]
			p.mu.Unlock()
			return
		}
		p.mu.Unlock()
		time.Sleep(50 * time.Millisecond)
	}
	p.t.Fatalf("não apareceu %q em:\n%s", s, p.out)
}

func calls(d string) string { b, _ := os.ReadFile(d + "/calls"); return string(b) }

func TestPanelOpensHarnessAndReturns(t *testing.T) {
	d, env := setup(t, 800)
	p := start(t, env)
	p.expect("Raciocínio")
	p.f.WriteString("\x1b[C") // low -> high
	p.f.WriteString("\r")
	p.expect("HARNESS-ABERTO")
	p.f.WriteString("ola\n")
	p.expect("\x1b[?1049h") // o painel abriu de novo
	p.expect("Raciocínio")
	if got := calls(d); got != "-m a -t high\nli:ola\n" {
		t.Fatalf("%q", got)
	}
	p.f.WriteString("\r") // o nível escolhido continua valendo
	p.expect("HARNESS-ABERTO")
	if got := calls(d); !strings.HasSuffix(got, "li:ola\n-m a -t high\n") {
		t.Fatalf("%q", got)
	}
}

func TestPanelAsksWhenVRAMIsShort(t *testing.T) {
	d, env := setup(t, 2050)
	p := start(t, env)
	p.expect("Raciocínio")
	p.f.WriteString("\r")
	p.expect("sobrariam -334 MiB")
	p.f.WriteString("n")
	p.expect("cancelado")
	if calls(d) != "" || exists(d+"/logs/router.pid") {
		t.Fatal("carregou sem confirmar")
	}
	p.f.WriteString("\r")
	p.expect("Carregar mesmo assim")
	p.f.WriteString("s")
	p.expect("HARNESS-ABERTO")
}

func TestCLI(t *testing.T) {
	d, env := setup(t, 2050)
	c := exec.Command(self, "harness", "a", "low")
	c.Env = env
	if out, err := c.CombinedOutput(); err == nil || !strings.Contains(string(out), "sobrariam") || calls(d) != "" {
		t.Fatalf("sem terminal devia recusar: %v %s", err, out)
	}
	c = exec.Command(self, "harness", "b", "low") // b se ajusta sozinho
	c.Env = env
	if out, err := c.CombinedOutput(); err != nil || !strings.HasPrefix(calls(d), "-m b -t low\n") {
		t.Fatalf("%v %s", err, out)
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }
