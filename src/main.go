// llm — painel do llama.cpp (router na porta 9931) que abre o harness (~/Meus projetos/harness).
// Só stdlib: terminal em modo raw + mouse (SGR 1006). Build:
//
//	cd src && go build -o ../bin/llm .
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
	"unsafe"
)

const usage = `llm                          painel (teclado ou mouse)
llm harness [modelo] [nível] abre o harness direto no modelo (liga o router e espera carregar)
llm start | stop             liga / desliga o router (porta 9931)
llm status                   router, modelo carregado, VRAM
llm load <modelo>            carrega e espera ficar pronto
llm unload                   tira o modelo da VRAM (router continua no ar)
llm logs                     acompanha o log
Modelos: models.ini, na pasta do llm (a linha "; menu:" de cada seção é a descrição no painel)
`

var ( // var (não const) pra os testes apontarem para servidores e pastas falsos
	port      = "9931"
	base      = "http://127.0.0.1:" + port
	drm       = "/sys/class/drm/card1/device/"
	ollamaAPI = "http://127.0.0.1:11434"
	self, _   = os.Executable()                  // <pasta>/bin/llm, já sem symlink
	dir       = filepath.Dir(filepath.Dir(self)) // a pasta do projeto pode mudar de lugar
	iniPath   = filepath.Join(dir, "models.ini")
	logPath   = filepath.Join(dir, "logs", "router.log")
	pidPath   = filepath.Join(dir, "logs", "router.pid")

	levels  = []string{"off", "low", "high", "xhigh"} // os mesmos do harness (thinkLevels)
	spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

	quick = &http.Client{Timeout: 1500 * time.Millisecond}
	slow  = &http.Client{Timeout: 15 * time.Minute}
)

// ---------------------------------------------------------------- backend

type model struct {
	id, desc string
	vram     int // MiB que ocupa carregado ("; vram:" no ini); 0 = o --fit se ajusta sozinho
}

func readModels() []model {
	b, err := os.ReadFile(iniPath)
	if err != nil {
		return nil
	}
	var ms []model
	cur := -1
	for _, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimSpace(ln)
		switch {
		case strings.HasPrefix(ln, "[") && strings.HasSuffix(ln, "]"):
			cur = -1
			if id := ln[1 : len(ln)-1]; id != "*" {
				ms = append(ms, model{id: id})
				cur = len(ms) - 1
			}
		case strings.HasPrefix(ln, "; menu:") && cur >= 0:
			ms[cur].desc = strings.TrimSpace(strings.TrimPrefix(ln, "; menu:"))
		case strings.HasPrefix(ln, "; vram:") && cur >= 0:
			ms[cur].vram, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(ln, "; vram:")))
		}
	}
	return ms
}

func known(id string) bool {
	for _, m := range readModels() {
		if m.id == id {
			return true
		}
	}
	return false
}

// pid do router se ele estiver vivo (confere o nome do processo, não só o pid)
func routerPID() int {
	b, err := os.ReadFile(pidPath)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid <= 0 {
		return 0
	}
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil || strings.TrimSpace(string(comm)) != "llama-server" {
		return 0
	}
	return pid
}

// id -> estado (loaded, loading, unloaded…)
func routerModels() (map[string]string, error) {
	r, err := quick.Get(base + "/models")
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	var v struct {
		Data []struct {
			ID     string `json:"id"`
			Status struct {
				Value string `json:"value"`
			} `json:"status"`
		} `json:"data"`
	}
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, d := range v.Data {
		m[d.ID] = d.Status.Value
	}
	return m, nil
}

func ollamaLoaded() []string {
	r, err := quick.Get(ollamaAPI + "/api/ps")
	if err != nil {
		return nil
	}
	defer r.Body.Close()
	var v struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	json.NewDecoder(r.Body).Decode(&v)
	var out []string
	for _, m := range v.Models {
		out = append(out, m.Name)
	}
	return out
}

func stopOllama(names []string) {
	for _, n := range names {
		exec.Command("ollama", "stop", n).Run()
	}
	for i := 0; i < 60 && len(ollamaLoaded()) > 0; i++ {
		time.Sleep(250 * time.Millisecond)
	}
}

func mib(f string) int {
	b, _ := os.ReadFile(drm + f)
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n >> 20
}

type status struct {
	pid                 int
	states              map[string]string
	vramUsed, vramTotal int
	ollama              []string
}

func (s status) active() (string, string) {
	for id, st := range s.states {
		if st != "unloaded" {
			return id, st
		}
	}
	return "", ""
}

func getStatus() status {
	s := status{pid: routerPID(), ollama: ollamaLoaded()}
	if s.pid > 0 {
		s.states, _ = routerModels()
	}
	s.vramUsed, s.vramTotal = mib("mem_info_vram_used"), mib("mem_info_vram_total")
	return s
}

const minFree = 500 // MiB; com a VRAM no limite o Hyprland já caiu

// quanto o router e os filhos dele (um processo por modelo) ocupam na VRAM, em MiB
func routerVRAM(pid int) int {
	if pid == 0 {
		return 0
	}
	pids := []string{strconv.Itoa(pid)}
	tasks, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/children", pid)) // o filho pertence à thread que o criou
	for _, t := range tasks {
		b, _ := os.ReadFile(t)
		pids = append(pids, strings.Fields(string(b))...)
	}
	seen, kib := map[string]bool{}, 0
	for _, p := range pids {
		infos, _ := filepath.Glob("/proc/" + p + "/fdinfo/*")
		for _, f := range infos {
			b, _ := os.ReadFile(f)
			client, n := "", 0
			for _, l := range strings.Split(string(b), "\n") {
				k, v, _ := strings.Cut(l, ":")
				if v = strings.TrimSpace(v); k == "drm-client-id" {
					client = v
				} else if k == "drm-memory-vram" {
					n, _ = strconv.Atoi(strings.TrimSuffix(v, " KiB"))
				}
			}
			if client != "" && !seen[client] { // vários fds podem ser o mesmo cliente
				seen[client] = true
				kib += n
			}
		}
	}
	return kib >> 10
}

// vramLeft calcula o que sobraria com o modelo carregado; freed é o que o modelo atual vai liberar.
// ok = pode carregar sem perguntar.
func vramLeft(m model, s status, freed int) (left int, ok bool) {
	if m.vram == 0 || s.vramTotal == 0 || s.states[m.id] == "loaded" {
		return 0, true
	}
	left = s.vramTotal - s.vramUsed + freed - m.vram
	return left, left >= minFree
}

// vramWarn devolve o aviso se o modelo não cabe com folga; "" = pode carregar.
func vramWarn(id string) string {
	for _, m := range readModels() {
		if m.id == id {
			s := getStatus()
			if left, ok := vramLeft(m, s, routerVRAM(s.pid)); !ok {
				return fmt.Sprintf("%s ocupa ~%d MiB: sobrariam %d MiB de VRAM (mínimo %d). Feche programas antes.", id, m.vram, left, minFree)
			}
		}
	}
	return ""
}

func startRouter() error {
	if routerPID() > 0 {
		return nil
	}
	os.MkdirAll(filepath.Dir(logPath), 0o755)
	f, err := os.Create(logPath)
	if err != nil {
		return err
	}
	defer f.Close()
	// --models-preset : config por modelo (models.ini)
	// --models-max 1  : 1 modelo por vez; trocar de modelo descarrega o anterior antes
	// --host 127.0.0.1: só acesso local
	// --cors-origins localhost: sites abertos no navegador não podem usar a API local
	cmd := exec.Command("llama-server", "--models-preset", iniPath, "--models-max", "1",
		"--host", "127.0.0.1", "--port", port, "--cors-origins", "localhost")
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // sobrevive ao fechar o terminal
	if err := cmd.Start(); err != nil {
		return err
	}
	os.WriteFile(pidPath, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o644)
	go cmd.Wait()
	for i := 0; i < 60; i++ {
		if r, err := quick.Get(base + "/health"); err == nil {
			r.Body.Close()
			if r.StatusCode == 200 {
				return nil
			}
		}
		if routerPID() == 0 {
			return errors.New("o router não subiu — veja o log (l)")
		}
		time.Sleep(250 * time.Millisecond)
	}
	return errors.New("o router não respondeu em 15 s — veja o log (l)")
}

func stopRouter() error {
	pid := routerPID()
	if pid > 0 {
		syscall.Kill(pid, syscall.SIGTERM)
		for i := 0; i < 60 && routerPID() > 0; i++ {
			time.Sleep(250 * time.Millisecond)
		}
		if routerPID() > 0 {
			return errors.New("o router não parou em 15 s")
		}
	}
	os.Remove(pidPath)
	return nil
}

func post(path, id string) (int, string, error) {
	r, err := slow.Post(base+path, "application/json", strings.NewReader(fmt.Sprintf(`{"model":%q}`, id)))
	if err != nil {
		return 0, "", err
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, strings.TrimSpace(string(b)), nil
}

// pede pro router carregar e espera o estado virar "loaded"
func loadWait(ctx context.Context, id string) error {
	if s, _ := routerModels(); s[id] == "loaded" {
		return nil
	}
	refused := make(chan string, 1)
	go func() {
		code, body, err := post("/models/load", id)
		switch {
		case err != nil:
			refused <- err.Error()
		case code >= 300:
			refused <- body
		default:
			refused <- ""
		}
	}()
	seen := false
	for deadline := time.Now().Add(15 * time.Minute); time.Now().Before(deadline); {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
		s, err := routerModels()
		if err != nil {
			if routerPID() == 0 {
				return errors.New("o router caiu — veja o log (l)")
			}
			continue
		}
		switch st := s[id]; {
		case st == "loaded":
			return nil
		case st != "" && st != "unloaded":
			seen = true
		case seen:
			return fmt.Errorf("%s não carregou — veja o log (l)", id)
		}
		select {
		case e := <-refused:
			if e != "" && !seen {
				return fmt.Errorf("o router recusou: %s", oneLine(e, 120))
			}
		default:
		}
	}
	return errors.New("demorou mais de 15 min")
}

func unloadAll() []string {
	s, err := routerModels()
	if err != nil {
		return nil
	}
	var ids []string
	for id, st := range s {
		if st != "unloaded" {
			post("/models/unload", id)
			ids = append(ids, id)
		}
	}
	for i := 0; i < 40 && len(ids) > 0; i++ {
		s, _ := routerModels()
		pending := false
		for _, id := range ids {
			if st := s[id]; st != "unloaded" && st != "" {
				pending = true
			}
		}
		if !pending {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	return ids
}

// harnessCmd monta o comando do harness, com o caminho completo
func harnessCmd(id, lvl string) ([]string, error) {
	p, err := exec.LookPath("harness")
	if err != nil { // aberto fora do shell, o PATH pode não ter ~/go/bin
		p, err = exec.LookPath(filepath.Join(os.Getenv("HOME"), "go", "bin", "harness"))
	}
	if err != nil {
		return nil, errors.New("harness não encontrado no PATH (cd ~/'Meus projetos/harness' && go install .)")
	}
	args := []string{p, "-m", id}
	if lvl != "" {
		args = append(args, "-t", lvl)
	}
	return args, nil
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// ---------------------------------------------------------------- terminal

func ioctl(fd, req uintptr, arg unsafe.Pointer) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg)); e != 0 {
		return e
	}
	return nil
}

func isTTY(fd uintptr) bool {
	var t syscall.Termios
	return ioctl(fd, syscall.TCGETS, unsafe.Pointer(&t)) == nil
}

func termSize() (int, int) {
	var ws struct{ row, col, x, y uint16 }
	if ioctl(1, syscall.TIOCGWINSZ, unsafe.Pointer(&ws)) != nil || ws.col == 0 {
		return 80, 24
	}
	return int(ws.col), int(ws.row)
}

type tty struct{ old syscall.Termios }

func (t *tty) enter() error {
	if err := ioctl(0, syscall.TCGETS, unsafe.Pointer(&t.old)); err != nil {
		return err
	}
	n := t.old
	n.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	n.Oflag &^= syscall.OPOST
	n.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	n.Cflag &^= syscall.CSIZE | syscall.PARENB
	n.Cflag |= syscall.CS8
	n.Cc[syscall.VMIN], n.Cc[syscall.VTIME] = 1, 0
	if err := ioctl(0, syscall.TCSETS, unsafe.Pointer(&n)); err != nil {
		return err
	}
	// tela alternativa, sem cursor, mouse com coordenadas SGR
	os.Stdout.WriteString("\x1b[?1049h\x1b[?25l\x1b[?1000h\x1b[?1006h\x1b[2J")
	return nil
}

func (t *tty) leave() {
	os.Stdout.WriteString("\x1b[?1000l\x1b[?1006l\x1b[?25h\x1b[?1049l")
	time.Sleep(60 * time.Millisecond)                                            // deixa chegar o "soltou o botão" do último clique…
	syscall.Syscall(syscall.SYS_IOCTL, 0, 0x540B /* TCFLSH */, syscall.TCIFLUSH) // …e descarta
	ioctl(0, syscall.TCSETS, unsafe.Pointer(&t.old))
}

type ev struct {
	key   string // tecla; vazio se for mouse
	click bool
	wheel int
	x, y  int
}

func readInput(ch chan<- ev) {
	buf := make([]byte, 512)
	for {
		n, err := os.Stdin.Read(buf)
		if err != nil {
			ch <- ev{key: "ctrl-c"}
			return
		}
		parseInput(buf[:n], ch)
	}
}

func parseInput(b []byte, ch chan<- ev) {
	for len(b) > 0 {
		if b[0] != 0x1b {
			switch b[0] {
			case '\r', '\n':
				ch <- ev{key: "enter"}
			case 3:
				ch <- ev{key: "ctrl-c"}
			case '\t':
				ch <- ev{key: "tab"}
			default:
				r, sz := utf8.DecodeRune(b)
				ch <- ev{key: string(unicode.ToLower(r))}
				b = b[sz:]
				continue
			}
			b = b[1:]
			continue
		}
		if len(b) == 1 {
			ch <- ev{key: "esc"}
			return
		}
		if b[1] != '[' && b[1] != 'O' { // Alt+tecla: ignora
			b = b[2:]
			continue
		}
		i := 2
		for i < len(b) && (b[i] < 0x40 || b[i] > 0x7e) {
			i++
		}
		if i == len(b) {
			return
		}
		seq, fin := string(b[2:i]), b[i]
		b = b[i+1:]
		if strings.HasPrefix(seq, "<") { // mouse: ESC [ < botão ; x ; y (M aperta | m solta)
			p := strings.Split(seq[1:], ";")
			if len(p) != 3 || fin != 'M' {
				continue
			}
			btn, _ := strconv.Atoi(p[0])
			x, _ := strconv.Atoi(p[1])
			y, _ := strconv.Atoi(p[2])
			switch {
			case btn&64 != 0 && btn&1 == 0:
				ch <- ev{wheel: -1}
			case btn&64 != 0:
				ch <- ev{wheel: 1}
			case btn&(3|32) == 0:
				ch <- ev{click: true, x: x - 1, y: y - 1}
			}
			continue
		}
		switch fin {
		case 'A':
			ch <- ev{key: "up"}
		case 'B':
			ch <- ev{key: "down"}
		case 'C':
			ch <- ev{key: "right"}
		case 'D':
			ch <- ev{key: "left"}
		}
	}
}

// ---------------------------------------------------------------- painel

const (
	modeMain = iota
	modeConfirm
	modeLog
)

type result struct {
	msg    string
	level  int // 0 ok, 1 aviso, 2 erro
	execID string

	ask, label string // pergunta antes de seguir com work
	work       workFn
}

type update struct {
	stage string
	done  *result
}

type workFn func(ctx context.Context, stage func(string)) result

type seg struct{ text, sgr, zone string }
type zone struct {
	y, x0, x1 int
	id        string
}

type app struct {
	models    []model
	sel       int
	think     int
	st        status
	gotStatus bool
	mode      int

	busy    string
	busyT0  time.Time
	cancel  context.CancelFunc
	updates chan update
	kick    chan struct{}

	msg      string
	msgLevel int

	pendAsk   string
	pendLabel string
	pendWork  workFn

	zones     []zone
	w, h      int
	frame     int
	lastClick time.Time
	lastRow   int
	execID    string
}

func c(sgr, t string) seg     { return seg{text: t, sgr: sgr} }
func z(id, sgr, t string) seg { return seg{text: t, sgr: sgr, zone: id} }

func width(row []seg) int {
	n := 0
	for _, s := range row {
		n += utf8.RuneCountInString(s.text)
	}
	return n
}

func pad(s string, w int) string {
	return s + strings.Repeat(" ", max(0, w-utf8.RuneCountInString(s)))
}

func button(id, sgr, label string, key rune) []seg {
	rs := []rune(" " + label + " ")
	for i, r := range rs {
		if key != 0 && unicode.ToLower(r) == key { // letra do atalho sublinhada
			return []seg{z(id, sgr, string(rs[:i])), z(id, sgr+";4", string(r)), z(id, sgr, string(rs[i+1:])), c("", "  ")}
		}
	}
	return []seg{z(id, sgr, string(rs)), c("", "  ")}
}

// runTUI abre o painel; think e msg vêm de volta quando o harness aberto por ele termina.
func runTUI(think int, msg string) {
	var t tty
	if err := t.enter(); err != nil {
		fmt.Fprintln(os.Stderr, "llm: terminal:", err)
		os.Exit(1)
	}
	a := &app{models: readModels(), think: think, updates: make(chan update, 8), kick: make(chan struct{}, 1), lastRow: -1}
	a.w, a.h = termSize()
	if msg != "" {
		a.note(2, msg)
	}

	events := make(chan ev, 32)
	go readInput(events)
	stCh := make(chan status, 1)
	go a.poll(stCh)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGWINCH, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	tick := time.NewTicker(100 * time.Millisecond)

	quit, dirty := false, true
	for !quit && a.execID == "" {
		if dirty {
			a.flush(a.view())
			dirty = false
		}
		select {
		case e := <-events:
			quit, dirty = a.handle(e), true
		case s := <-stCh:
			a.setStatus(s)
			dirty = true
		case u := <-a.updates:
			a.apply(u)
			dirty = true
		case s := <-sig:
			if s != syscall.SIGWINCH {
				quit = true
			}
			a.w, a.h = termSize()
			os.Stdout.WriteString("\x1b[2J")
			dirty = true
		case <-tick.C:
			if a.busy != "" || a.mode == modeLog {
				a.frame++
				dirty = true
			}
		}
	}
	t.leave()
	if a.execID != "" {
		lvl := levels[a.think]
		fmt.Printf("abrindo o harness: %s · raciocínio %s\n", a.execID, lvl)
		// troca de processo: a goroutine que lê o teclado do painel não pode sobreviver junto do harness
		if err := syscall.Exec(self, []string{"llm", "__open", a.execID, lvl}, os.Environ()); err != nil {
			die(err.Error())
		}
	}
}

// openAndReturn roda o harness como filho e reabre o painel quando ele termina.
func openAndReturn(id, lvl string) {
	signal.Notify(make(chan os.Signal, 1), syscall.SIGINT, syscall.SIGQUIT) // Ctrl+C é do harness
	msg := ""
	if args, err := harnessCmd(id, lvl); err != nil {
		msg = err.Error()
	} else {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Args[0] = "harness"
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			msg = "o harness terminou com erro: " + err.Error()
		}
	}
	if err := syscall.Exec(self, []string{"llm", "__panel", lvl, msg}, os.Environ()); err != nil {
		die(err.Error())
	}
}

func (a *app) poll(ch chan<- status) {
	for {
		ch <- getStatus()
		select {
		case <-a.kick:
		case <-time.After(700 * time.Millisecond):
		}
	}
}

func (a *app) refresh() {
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

func (a *app) setStatus(s status) {
	a.st = s
	if !a.gotStatus {
		a.gotStatus = true
		if id, _ := s.active(); id != "" {
			for i, m := range a.models {
				if m.id == id {
					a.sel = i
				}
			}
		}
	}
}

func (a *app) note(level int, msg string) { a.msg, a.msgLevel = msg, level }

func (a *app) move(d int) {
	if n := len(a.models); n > 0 {
		a.sel = (a.sel + d + n) % n
	}
}

func (a *app) run(label string, work workFn) {
	ctx, cancel := context.WithCancel(context.Background())
	a.busy, a.busyT0, a.cancel, a.msg = label, time.Now(), cancel, ""
	go func() {
		r := work(ctx, func(s string) { a.updates <- update{stage: s} })
		a.updates <- update{done: &r}
	}()
}

func (a *app) apply(u update) {
	if u.done == nil {
		a.busy = u.stage
		return
	}
	if a.cancel != nil {
		a.cancel()
	}
	a.busy, a.cancel = "", nil
	if d := u.done; d.ask != "" {
		a.mode, a.pendAsk, a.pendLabel, a.pendWork = modeConfirm, d.ask, d.label, d.work
		a.refresh()
		return
	}
	a.note(u.done.level, u.done.msg)
	a.execID = u.done.execID
	a.refresh()
}

// carregar modelo com o Ollama ocupando a VRAM estoura os 8 GB: pergunta antes
func (a *app) needVRAM(label string, work workFn) {
	if len(a.st.ollama) > 0 {
		a.mode, a.pendLabel, a.pendWork = modeConfirm, label, work
		a.pendAsk = "O Ollama está com " + strings.Join(a.st.ollama, ", ") + " na VRAM — os dois juntos estouram os 8 GB."
		return
	}
	a.run(label, work)
}

// load carrega o modelo e chama done; se a VRAM não der com folga, pergunta antes.
func (a *app) load(id string, done func() result) {
	label := "carregando " + id + "…"
	work := func(ctx context.Context, stage func(string)) result {
		if r, ok := startAndLoad(ctx, stage, id); !ok {
			return r
		}
		return done()
	}
	a.needVRAM(label, func(ctx context.Context, stage func(string)) result {
		if w := vramWarn(id); w != "" { // aqui o Ollama já saiu da VRAM
			return result{ask: w, label: label, work: work}
		}
		return work(ctx, stage)
	})
}

func fail(err error) result { return result{msg: err.Error(), level: 2} }

// o router só lê o models.ini ao subir: modelo novo no ini exige reiniciar
func routerLacks(id string) bool {
	if routerPID() == 0 {
		return false
	}
	s, err := routerModels()
	if err != nil {
		return false
	}
	_, ok := s[id]
	return !ok
}

func startAndLoad(ctx context.Context, stage func(string), id string) (result, bool) {
	if routerLacks(id) {
		stage("reiniciando o router (modelo novo no models.ini)…")
		if err := stopRouter(); err != nil {
			return fail(err), false
		}
	}
	if routerPID() == 0 {
		stage("ligando o router…")
		if err := startRouter(); err != nil {
			return fail(err), false
		}
		stage("carregando " + id + "…")
	}
	if err := loadWait(ctx, id); err != nil {
		if ctx.Err() != nil {
			return result{msg: "parei de esperar — " + id + " continua carregando no router", level: 1}, false
		}
		return fail(err), false
	}
	return result{}, true
}

func (a *app) handle(e ev) bool {
	if e.key == "ctrl-c" {
		return true
	}
	if e.click {
		for _, zn := range a.zones {
			if zn.y == e.y && e.x >= zn.x0 && e.x < zn.x1 {
				return a.do(zn.id, true)
			}
		}
		return false
	}
	if e.wheel != 0 {
		if a.mode == modeMain {
			a.move(e.wheel)
		}
		return false
	}
	switch a.mode {
	case modeLog:
		switch e.key {
		case "esc", "q", "l", "enter":
			a.mode = modeMain
		}
		return false
	case modeConfirm:
		switch e.key {
		case "s", "y", "enter":
			return a.do("yes", false)
		case "n", "esc", "q":
			return a.do("no", false)
		}
		return false
	}
	switch e.key {
	case "up", "k":
		a.move(-1)
	case "down", "j":
		a.move(1)
	case "left":
		a.think = (a.think + len(levels) - 1) % len(levels)
	case "right", "t", "tab":
		a.think = (a.think + 1) % len(levels)
	case "enter", "p":
		return a.do("harness", false)
	case "c":
		return a.do("load", false)
	case "d":
		return a.do("unload", false)
	case "r":
		return a.do("router", false)
	case "l":
		return a.do("log", false)
	case "q", "s":
		return true
	case "esc":
		if a.cancel != nil {
			a.cancel()
			return false
		}
		return true
	default:
		if n, err := strconv.Atoi(e.key); err == nil && n >= 1 && n <= len(a.models) {
			a.sel = n - 1
		}
	}
	return false
}

func (a *app) do(id string, mouse bool) bool {
	switch {
	case strings.HasPrefix(id, "model:"):
		i, _ := strconv.Atoi(id[6:])
		double := mouse && i == a.lastRow && time.Since(a.lastClick) < 450*time.Millisecond
		a.sel, a.lastRow, a.lastClick = i, i, time.Now()
		if double {
			return a.do("harness", false)
		}
		return false
	case strings.HasPrefix(id, "think:"):
		a.think, _ = strconv.Atoi(id[6:])
		return false
	}
	switch id {
	case "quit":
		return true
	case "log":
		a.mode = modeLog
		return false
	case "back":
		a.mode = modeMain
		return false
	case "no":
		a.mode, a.pendWork = modeMain, nil
		a.note(1, "cancelado")
		return false
	}
	if a.busy != "" {
		a.note(1, "aguarde: "+a.busy)
		return false
	}
	if len(a.models) == 0 {
		a.note(2, "nenhum modelo em "+iniPath)
		return false
	}
	m := a.models[a.sel].id
	switch id {
	case "harness":
		a.load(m, func() result { return result{execID: m} })
	case "load":
		a.load(m, func() result {
			return result{msg: fmt.Sprintf("%s pronto · VRAM %d/%d MiB", m, mib("mem_info_vram_used"), mib("mem_info_vram_total"))}
		})
	case "unload":
		a.run("descarregando…", func(ctx context.Context, stage func(string)) result {
			ids := unloadAll()
			if len(ids) == 0 {
				return result{msg: "nenhum modelo carregado", level: 1}
			}
			return result{msg: "descarregado: " + strings.Join(ids, ", ")}
		})
	case "router":
		if a.st.pid > 0 {
			a.run("desligando o router…", func(ctx context.Context, stage func(string)) result {
				if err := stopRouter(); err != nil {
					return fail(err)
				}
				return result{msg: "router desligado"}
			})
		} else {
			a.run("ligando o router…", func(ctx context.Context, stage func(string)) result {
				if err := startRouter(); err != nil {
					return fail(err)
				}
				return result{msg: "router no ar"}
			})
		}
	case "yes":
		names, label, work := a.st.ollama, a.pendLabel, a.pendWork
		a.mode, a.pendWork = modeMain, nil
		if work == nil {
			return false
		}
		if len(names) == 0 {
			a.run(label, work)
			return false
		}
		a.run("descarregando do Ollama…", func(ctx context.Context, stage func(string)) result {
			stopOllama(names)
			if len(ollamaLoaded()) > 0 {
				return fail(errors.New("o Ollama não descarregou — tente `ollama stop <modelo>`"))
			}
			stage(label)
			return work(ctx, stage)
		})
	}
	return false
}

func (a *app) vramLine() []seg {
	u, t := a.st.vramUsed, a.st.vramTotal
	if t == 0 {
		return nil
	}
	free := t - u
	col := "32"
	if free < 800 {
		col = "33"
	}
	if free < 500 {
		col = "31"
	}
	const n = 24
	f := min(n, u*n/t)
	return []seg{c("2", " VRAM "), c(col, strings.Repeat("█", f)), c("2", strings.Repeat("░", n-f)),
		c("", fmt.Sprintf(" %d/%d MiB", u, t)), c(col, fmt.Sprintf(" · livre %d MiB", free))}
}

func (a *app) view() [][]seg {
	if a.mode == modeLog {
		return a.viewLog()
	}
	var L [][]seg
	add := func(s ...seg) { L = append(L, s) }

	add(c("1", " llm"), c("2", " · llama.cpp + harness"))
	if a.st.pid > 0 {
		add(c("32", " ● router no ar"), c("2", fmt.Sprintf("  pid %d · %s", a.st.pid, base)))
	} else {
		add(c("2", " ○ router desligado — liga sozinho quando você abre um modelo"))
	}
	add(a.vramLine()...)
	if len(a.st.ollama) > 0 {
		add(c("33", " ! Ollama ocupando a VRAM: "+strings.Join(a.st.ollama, ", ")))
	}

	add()
	add(c("1", " Modelo"))
	act, actSt := a.st.active()
	w := 0
	for _, m := range a.models {
		w = max(w, utf8.RuneCountInString(m.id))
	}
	for i, m := range a.models {
		id := "model:" + strconv.Itoa(i)
		pointer, idSGR := "   ", ""
		if i == a.sel {
			pointer, idSGR = " ❯ ", "1;36"
		}
		dot, tail := z(id, "", "  "), seg{}
		if m.id == act {
			if actSt == "loaded" {
				dot, tail = z(id, "32", "● "), z(id, "32", "  carregado")
			} else {
				dot, tail = z(id, "33", "◐ "), z(id, "33", "  "+actSt+"…")
			}
		}
		row := []seg{z(id, "1;36", pointer), dot, z(id, idSGR, pad(m.id, w)), z(id, "2", "  "+m.desc), tail}
		add(append(row, z(id, "", strings.Repeat(" ", max(0, a.w-width(row)))))...)
	}

	add()
	row := []seg{c("1", " Raciocínio  ")}
	for i, l := range levels {
		sgr := "2"
		if i == a.think {
			sgr = "1;30;46"
		}
		row = append(row, z("think:"+strconv.Itoa(i), sgr, " "+l+" "), c("", " "))
	}
	add(row...)

	add()
	if a.mode == modeConfirm {
		add(c("33", " ! "+a.pendAsk))
		yes := "Carregar mesmo assim (s)"
		if len(a.st.ollama) > 0 {
			yes = "Descarregar do Ollama e continuar (s)"
		}
		r := []seg{c("", " ")}
		r = append(r, button("yes", "1;30;43", yes, 0)...)
		add(append(r, button("no", "7", "Cancelar (n)", 0)...)...)
	} else {
		routerLabel := "Ligar router"
		if a.st.pid > 0 {
			routerLabel = "Desligar router"
		}
		r := []seg{c("", " ")}
		r = append(r, button("harness", "1;30;42", "▶ Abrir no harness", 0)...)
		r = append(r, button("load", "7", "Carregar", 'c')...)
		r = append(r, button("unload", "7", "Descarregar", 'd')...)
		r = append(r, button("router", "7", routerLabel, 'r')...)
		r = append(r, button("log", "7", "Log", 'l')...)
		add(append(r, button("quit", "7", "Sair", 's')...)...)
	}

	add()
	switch {
	case a.busy != "":
		add(c("36", " "+spinner[a.frame%len(spinner)]+" "), c("", a.busy),
			c("2", fmt.Sprintf(" %ds · VRAM %d MiB · Esc para de esperar", int(time.Since(a.busyT0).Seconds()), a.st.vramUsed)))
	case a.msg != "":
		add(c([]string{"32", "33", "31"}[a.msgLevel], " "+a.msg))
	default:
		add()
	}
	add(c("2", " ↑↓ ou clique: modelo · ←→: raciocínio · Enter ou duplo clique: abre no harness"))
	return L
}

func (a *app) viewLog() [][]seg {
	L := [][]seg{{c("1", " Log do router"), c("2", "  "+logPath+"   ")}, {}}
	L[0] = append(L[0], button("back", "7", "← Voltar (Esc)", 0)...)
	for _, l := range tailLines(logPath, max(1, a.h-3)) {
		L = append(L, []seg{c("", " "+l)})
	}
	return L
}

func tailLines(path string, n int) []string {
	f, err := os.Open(path)
	if err != nil {
		return []string{"(sem log ainda)"}
	}
	defer f.Close()
	fi, _ := f.Stat()
	off := max(0, fi.Size()-64*1024)
	f.Seek(off, io.SeekStart)
	b, _ := io.ReadAll(f)
	ls := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if off > 0 && len(ls) > 1 {
		ls = ls[1:]
	}
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	for i := range ls {
		ls[i] = strings.Map(func(r rune) rune {
			switch {
			case r == '\t':
				return ' '
			case r < 32 || r == 127:
				return -1
			}
			return r
		}, ls[i])
	}
	return ls
}

// desenha o quadro inteiro e anota onde fica cada área clicável
func (a *app) flush(lines [][]seg) {
	var b strings.Builder
	b.WriteString("\x1b[?2026h\x1b[H")
	a.zones = a.zones[:0]
	for y, ln := range lines {
		if y >= a.h {
			break
		}
		x := 0
		for _, s := range ln {
			t := s.text
			if room := a.w - x; utf8.RuneCountInString(t) > room {
				t = string([]rune(t)[:max(0, room)])
			}
			n := utf8.RuneCountInString(t)
			if n == 0 {
				continue
			}
			if s.zone != "" {
				a.zones = append(a.zones, zone{y, x, x + n, s.zone})
			}
			if s.sgr != "" {
				b.WriteString("\x1b[" + s.sgr + "m" + t + "\x1b[0m")
			} else {
				b.WriteString(t)
			}
			x += n
		}
		b.WriteString("\x1b[K")
		if y < len(lines)-1 && y < a.h-1 {
			b.WriteString("\r\n")
		}
	}
	b.WriteString("\x1b[J\x1b[?2026l")
	os.Stdout.WriteString(b.String())
}

// ---------------------------------------------------------------- CLI

func die(msg string) {
	fmt.Fprintln(os.Stderr, "llm:", msg)
	os.Exit(1)
}

func needKnown(id string) {
	if known(id) {
		return
	}
	fmt.Fprintf(os.Stderr, "llm: modelo desconhecido: %s\nmodelos:\n", id)
	for _, m := range readModels() {
		fmt.Fprintln(os.Stderr, "  "+m.id)
	}
	os.Exit(1)
}

func freeOllamaCLI() bool {
	names := ollamaLoaded()
	if len(names) == 0 {
		return true
	}
	fmt.Printf("O Ollama está com %s na VRAM — os dois juntos estouram os 8 GB.\n", strings.Join(names, ", "))
	if !isTTY(0) {
		fmt.Println("Descarregue antes: ollama stop <modelo>")
		return false
	}
	fmt.Print("Descarregar do Ollama agora? [s/N] ")
	var ans string
	fmt.Scanln(&ans)
	if a := strings.ToLower(ans); !strings.HasPrefix(a, "s") && !strings.HasPrefix(a, "y") {
		fmt.Println("cancelado")
		return false
	}
	stopOllama(names)
	return true
}

// vramCLI avisa quando o modelo não cabe com folga; sem terminal, recusa.
func vramCLI(id string) bool {
	w := vramWarn(id)
	if w == "" {
		return true
	}
	fmt.Println(w)
	if !isTTY(0) {
		return false
	}
	fmt.Print("Carregar mesmo assim? [s/N] ")
	var ans string
	fmt.Scanln(&ans)
	if a := strings.ToLower(ans); strings.HasPrefix(a, "s") || strings.HasPrefix(a, "y") {
		return true
	}
	fmt.Println("cancelado")
	return false
}

func startCLI(id string) bool {
	if id != "" && routerLacks(id) {
		fmt.Println("reiniciando o router (modelo novo no models.ini)…")
		if err := stopRouter(); err != nil {
			fmt.Println(err)
			return false
		}
	}
	if pid := routerPID(); pid > 0 {
		return true
	}
	fmt.Print("ligando o router… ")
	if err := startRouter(); err != nil {
		fmt.Println(err)
		return false
	}
	fmt.Printf("no ar em %s (pid %d)\n", base, routerPID())
	return true
}

func loadCLI(id string) bool {
	fmt.Printf("carregando %s ", id)
	done := make(chan error, 1)
	go func() { done <- loadWait(context.Background(), id) }()
	t0 := time.Now()
	for {
		select {
		case err := <-done:
			if err != nil {
				fmt.Println("✗", err)
				return false
			}
			fmt.Printf(" pronto em %.0fs · VRAM %d/%d MiB\n", time.Since(t0).Seconds(), mib("mem_info_vram_used"), mib("mem_info_vram_total"))
			return true
		case <-time.After(time.Second):
			fmt.Print(".")
		}
	}
}

func printStatus() {
	s := getStatus()
	if s.pid > 0 {
		fmt.Printf("● router no ar (pid %d) em %s\n", s.pid, base)
		id, st := s.active()
		if id == "" {
			id = "—"
		} else {
			id += " (" + st + ")"
		}
		fmt.Println("  carregado:", id)
	} else {
		fmt.Println("○ router parado")
	}
	fmt.Printf("  VRAM: %d/%d MiB\n", s.vramUsed, s.vramTotal)
	if len(s.ollama) > 0 {
		fmt.Println("  ! o Ollama também está com modelo carregado:", strings.Join(s.ollama, ", "))
	}
}

func main() {
	args := os.Args[1:]
	interactive := isTTY(0) && isTTY(1)
	if len(args) == 0 {
		if interactive {
			runTUI(1, "")
		} else {
			printStatus()
		}
		return
	}
	switch args[0] {
	case "harness":
		if len(args) < 2 {
			if !interactive {
				die("uso: llm harness <modelo> [off|low|high|xhigh]")
			}
			runTUI(1, "")
			return
		}
		needKnown(args[1])
		lvl := ""
		if len(args) > 2 {
			lvl = args[2]
		}
		if !freeOllamaCLI() || !vramCLI(args[1]) || !startCLI(args[1]) || !loadCLI(args[1]) {
			os.Exit(1)
		}
		h, err := harnessCmd(args[1], lvl)
		if err == nil {
			err = syscall.Exec(h[0], append([]string{"harness"}, h[1:]...), os.Environ())
		}
		if err != nil {
			die(err.Error())
		}
	case "__open", "__panel": // internos: o painel abre o harness e depois volta
		if len(args) != 3 || !interactive {
			die("uso interno do painel")
		}
		if args[0] == "__open" {
			openAndReturn(args[1], args[2])
		} else {
			runTUI(max(0, slices.Index(levels, args[1])), args[2])
		}
	case "start":
		if pid := routerPID(); pid > 0 {
			fmt.Printf("router já está no ar (pid %d)\n", pid)
			return
		}
		if !startCLI("") {
			os.Exit(1)
		}
	case "stop":
		if routerPID() == 0 {
			fmt.Println("router já está parado")
			return
		}
		if err := stopRouter(); err != nil {
			die(err.Error())
		}
		fmt.Printf("router parado · VRAM %d/%d MiB\n", mib("mem_info_vram_used"), mib("mem_info_vram_total"))
	case "status":
		printStatus()
	case "load":
		if len(args) < 2 {
			die("uso: llm load <modelo>")
		}
		needKnown(args[1])
		if !freeOllamaCLI() || !vramCLI(args[1]) || !startCLI(args[1]) || !loadCLI(args[1]) {
			os.Exit(1)
		}
	case "unload":
		ids := unloadAll()
		if len(ids) == 0 {
			fmt.Println("nenhum modelo carregado")
		} else {
			fmt.Println("descarregado:", strings.Join(ids, ", "))
		}
		fmt.Printf("VRAM %d/%d MiB\n", mib("mem_info_vram_used"), mib("mem_info_vram_total"))
	case "logs":
		tail, _ := exec.LookPath("tail")
		syscall.Exec(tail, []string{"tail", "-n", "40", "-f", logPath}, os.Environ())
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Print(usage)
		os.Exit(1)
	}
}
