package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/getAlby/hub/events"
	"github.com/getAlby/hub/lnclient/greenlight"
	"github.com/getAlby/hub/logger"
	"github.com/sirupsen/logrus"
)

// GreenlightSignerService supervises `glcli signer run` while the hub is unlocked.
type GreenlightSignerService struct {
	mu       sync.Mutex
	running  bool
	cancelFn context.CancelFunc
	wg       sync.WaitGroup
	dataDir  string
	network  string
	glcli    string
	pidPath  string
	lastErr  string
	// expectedSHA256, when set, pins the glcli binary. It reads the plaintext
	// hsm_secret, so a replaced binary must fail closed.
	expectedSHA256 string
	cmd            *exec.Cmd     // the live signer process, when spawned
	done           chan struct{} // closed when cmd exits

	eventPublisher       events.EventPublisher // nil in external-signer mode
	lastPublishedHealthy bool
}

func NewGreenlightSignerService() *GreenlightSignerService {
	return &GreenlightSignerService{lastPublishedHealthy: false}
}

func (s *GreenlightSignerService) Start(ctx context.Context, dataDir, network, glcliPath, expectedSHA256 string, eventPublisher events.EventPublisher) error {
	if network == "" {
		return fmt.Errorf("network required (set GREENLIGHT_NETWORK)")
	}
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	s.running = true
	s.dataDir = dataDir
	s.network = network
	s.glcli = glcliPath
	s.expectedSHA256 = expectedSHA256
	s.pidPath = filepath.Join(dataDir, "signer.pid")
	s.eventPublisher = eventPublisher
	s.lastPublishedHealthy = false
	child, cancel := context.WithCancel(ctx)
	s.cancelFn = cancel
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.supervise(child)
	}()
	logger.Logger.Info("Greenlight signer service started")
	return nil
}

func (s *GreenlightSignerService) Stop() {
	if err := s.StopWithError(); err != nil {
		logger.Logger.WithError(err).Warn("greenlight signer stop reported an error")
	}
}

func (s *GreenlightSignerService) StopWithError() error {
	return s.stop(true)
}

// StopProcess stops the supervised signer without deleting a seed the hub
// does not own. Failed non-product starts use this path.
func (s *GreenlightSignerService) StopProcess() error {
	return s.stop(false)
}

func (s *GreenlightSignerService) stop(shred bool) error {
	s.mu.Lock()
	dataDir := s.dataDir
	if !s.running {
		s.mu.Unlock()
		if !shred {
			return nil
		}
		return s.shredSeed(dataDir)
	}
	s.running = false
	cancel := s.cancelFn
	s.cancelFn = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.killSigner()
	s.wg.Wait()
	if !shred {
		logger.Logger.Info("Greenlight signer process stopped")
		return nil
	}
	err := s.shredSeed(dataDir)
	logger.Logger.Info("Greenlight signer service stopped")
	return err
}

func (s *GreenlightSignerService) dataDirPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dataDir
}

func (s *GreenlightSignerService) shredSeed(dataDir string) error {
	if dataDir == "" {
		return nil
	}
	if err := greenlight.ShredSeedFile(dataDir); err != nil {
		return fmt.Errorf("shred greenlight hsm_secret: %w", err)
	}
	return nil
}

func (s *GreenlightSignerService) IsRunning() bool {
	return s.processAlive()
}

func (s *GreenlightSignerService) Status() greenlight.SignerStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return greenlight.SignerStatus{
		Running:   s.isRunningLocked(),
		LastError: s.lastErr,
	}
}

func (s *GreenlightSignerService) LastError() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

func (s *GreenlightSignerService) setErr(msg string) {
	s.mu.Lock()
	s.lastErr = msg
	s.mu.Unlock()
}

// waitForSignerRunning polls for the supervised process instead of assuming a
// fixed startup delay. An explicit spawn error fails immediately; a node that
// never becomes ready fails only after the caller's deadline.
func waitForSignerRunning(s *GreenlightSignerService, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if s.IsRunning() {
			return true
		}
		if s.LastError() != "" {
			return false
		}
		if !time.Now().Before(deadline) {
			return false
		}
		<-ticker.C
	}
}

func (s *GreenlightSignerService) supervise(ctx context.Context) {
	if err := s.ensure(ctx); err != nil {
		s.setErr(err.Error())
		logger.Logger.WithError(err).Error("greenlight signer initial start failed (will retry)")
	} else {
		s.setErr("")
	}
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			s.killSigner()
			return
		case <-t.C:
			if err := s.ensure(ctx); err != nil {
				s.setErr(err.Error())
				s.publishHealth(false, err.Error())
				logger.Logger.WithError(err).Warn("greenlight signer unhealthy, retrying")
			} else if s.LastError() != "" {
				// recovered: error was set previously but ensure() now succeeds
				s.setErr("")
				s.publishHealth(true, "")
				logger.Logger.Info("greenlight signer healthy again")
			}
		}
	}
}

func (s *GreenlightSignerService) publishHealth(healthy bool, lastErr string) {
	if s.eventPublisher == nil {
		return
	}
	s.mu.Lock()
	if s.lastPublishedHealthy == healthy {
		s.mu.Unlock()
		return // no transition
	}
	s.lastPublishedHealthy = healthy
	s.mu.Unlock()
	props := map[string]interface{}{"healthy": healthy}
	if !healthy {
		props["error"] = lastErr
	}
	s.eventPublisher.Publish(&events.Event{
		Event:      "nwc_gl_signer_health",
		Properties: props,
	})
}

func (s *GreenlightSignerService) ensure(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if s.processAlive() {
		return nil
	}
	return s.spawn()
}

func (s *GreenlightSignerService) resolveBinary() (string, error) {
	return greenlight.ResolveGlcli(s.configuredGlcli())
}

func (s *GreenlightSignerService) configuredGlcli() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.glcli
}

// verifyBinarySHA256 keeps the service-level helper used by the signer tests.
// The authoritative implementation lives in the greenlight package so it can
// also gate provisioning before any glcli command executes.
func verifyBinarySHA256(bin, expected string) error {
	return greenlight.VerifyGlcliSHA256(bin, expected)
}

// checkGlcliCompat verifies the glcli binary supports the flags the hub
// relies on. gl-cli 0.1.1 (crates.io) lacks --backup-path; without it the
// signer would exit immediately and the node would be unable to sign.
func checkGlcliCompat(bin string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, bin, "signer", "run", "--help").CombinedOutput()
	if !strings.Contains(string(out), "--backup-path") {
		ver, _ := exec.CommandContext(ctx, bin, "--version").CombinedOutput()
		return fmt.Errorf("unsupported glcli %q (%s): signer run lacks --backup-path; install gl-cli >= 0.1.3 from https://github.com/Blockstream/greenlight", bin, strings.TrimSpace(string(ver)))
	}
	return nil
}

// reapOrphan kills a signer left behind by a previous hub process (hub
// crash), but only after proving the pid is the configured glcli binary for
// this data dir and its argv is a signer run. It returns an error and keeps
// the pid file when identity cannot be established or death is not confirmed,
// so callers never report a successful cleanup with a live signer.
func (s *GreenlightSignerService) reapOrphan(glcliPath string) error {
	processes, err := findSignerProcesses(s.dataDir)
	if err != nil {
		return err
	}
	if len(processes) == 0 {
		if err := os.Remove(s.pidPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove stale signer pid file: %w", err)
		}
		return nil
	}
	if glcliPath == "" {
		return fmt.Errorf("cannot verify orphan signer pid(s) %v: glcli path is unknown", processPids(processes))
	}
	for _, proc := range processes {
		if !matchesExecutable(proc.pid, proc.args, glcliPath) {
			exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", proc.pid))
			return fmt.Errorf("orphan signer pid %d does not match configured glcli %s (exe %q, argv0 %q)", proc.pid, glcliPath, exe, firstArg(proc.args))
		}
	}
	for _, proc := range processes {
		logger.Logger.WithField("pid", proc.pid).Warn("killing orphaned greenlight signer from a previous hub run")
		if err := killOrphanProcess(proc.pid); err != nil {
			return err
		}
	}
	for _, proc := range processes {
		if !waitForProcessDeath(proc.pid, 2*time.Second) {
			return fmt.Errorf("orphan signer pid %d is still alive after SIGKILL", proc.pid)
		}
	}
	if err := os.Remove(s.pidPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove signer pid file: %w", err)
	}
	return nil
}

type signerProcess struct {
	pid  int
	args []string
}

func processPids(processes []signerProcess) []int {
	pids := make([]int, 0, len(processes))
	for _, proc := range processes {
		pids = append(pids, proc.pid)
	}
	return pids
}

// findSignerProcesses proves whether a signer for this data dir exists. It
// scans procfs instead of trusting signer.pid, which may be stale, partial,
// or deleted. A missing pid file is not proof that no signer is running.
func findSignerProcesses(dataDir string) ([]signerProcess, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("scan processes for orphan signer: %w", err)
	}
	var processes []signerProcess
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 1 {
			continue
		}
		cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("inspect process %d for orphan signer: %w", pid, err)
		}
		args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
		if hasSignerRunForDataDir(args, dataDir) {
			processes = append(processes, signerProcess{pid: pid, args: args})
		}
	}
	return processes, nil
}

func killOrphanProcess(pid int) error {
	var killErr error
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		killErr = err
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		killErr = errors.Join(killErr, err)
	}
	if killErr != nil {
		return fmt.Errorf("kill orphan signer pid %d: %w", pid, killErr)
	}
	return nil
}

func hasSignerRunForDataDir(args []string, dataDir string) bool {
	hasSigner, hasRun, hasDataDir := false, false, false
	for i, arg := range args {
		switch arg {
		case "signer":
			hasSigner = true
		case "run":
			hasRun = true
		case "-d", "--data-dir":
			if i+1 < len(args) && filepath.Clean(args[i+1]) == filepath.Clean(dataDir) {
				hasDataDir = true
			}
		}
	}
	return hasSigner && hasRun && hasDataDir
}

func matchesExecutable(pid int, args []string, glcliPath string) bool {
	if glcliPath == "" {
		return false
	}
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	exeReadable := err == nil
	if exeReadable {
		exe = strings.TrimSuffix(exe, " (deleted)")
		if sameExecutable(exe, glcliPath) {
			return true
		}
		// A shell script's exe is the interpreter. Match argv only then.
		// A readable non-matching exe is a different program.
		if !isScriptInterpreter(exe) {
			return false
		}
	}
	for _, arg := range args {
		if sameExecutable(arg, glcliPath) {
			return true
		}
	}
	return false
}

func isScriptInterpreter(exe string) bool {
	switch filepath.Base(exe) {
	case "sh", "bash", "dash", "busybox":
		return true
	default:
		return false
	}
}

func waitForProcessDeath(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if processGone(pid) {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func processGone(pid int) bool {
	err := syscall.Kill(pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return true
	}
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	// A zombie is dead for cleanup purposes; its parent will reap it.
	if idx := strings.LastIndex(string(stat), ") "); idx >= 0 && idx+2 < len(stat) {
		return stat[idx+2] == 'Z'
	}
	return false
}

func sameExecutable(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ai, errA := os.Stat(a)
	bi, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}

func reapGreenlightSigner(dataDir, glcliPath string) error {
	if dataDir == "" {
		return nil
	}
	s := NewGreenlightSignerService()
	s.dataDir = dataDir
	s.glcli = glcliPath
	s.pidPath = filepath.Join(dataDir, "signer.pid")
	return s.reapOrphan(glcliPath)
}

func (s *GreenlightSignerService) spawn() error {
	bin, err := s.resolveBinary()
	if err != nil {
		return err
	}
	if err := verifyBinarySHA256(bin, s.expectedSHA256); err != nil {
		return err
	}
	if err := checkGlcliCompat(bin); err != nil {
		return err
	}
	s.mu.Lock()
	s.glcli = bin
	s.mu.Unlock()
	if err := s.reapOrphan(bin); err != nil {
		return fmt.Errorf("reap previous signer: %w", err)
	}
	backupPath := filepath.Join(s.dataDir, "backup.json")
	args := []string{
		"-d", s.dataDir,
		"-n", s.network,
		"signer", "run",
		"--backup-path", backupPath,
	}
	logPath := filepath.Join(s.dataDir, "signer.log")
	logF, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open signer log: %w", err)
	}
	_ = logF.Chmod(0o600)
	// output of this spawn starts here (the log is appended across runs)
	var logStart int64
	if st, err := logF.Stat(); err == nil {
		logStart = st.Size()
	}
	cmd := exec.Command(bin, args...) // #nosec G204 -- resolved glcli path, fixed argv, no shell
	cmd.Env = greenlight.BuildSignerGlcliEnv(os.Environ(), s.network)
	cmd.Stdout = logF
	cmd.Stderr = logF
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = logF.Close()
		return fmt.Errorf("spawn glcli signer: %w", err)
	}
	pid := cmd.Process.Pid
	done := make(chan struct{})
	if err := writePidFile(s.pidPath, pid); err != nil {
		logger.Logger.WithError(err).Warn("failed to write signer pid file; orphan scan will still find the signer")
	}
	s.mu.Lock()
	s.cmd = cmd
	s.done = done
	s.mu.Unlock()
	go func() {
		_ = cmd.Wait()
		_ = logF.Close()
		close(done)
		s.mu.Lock()
		if s.cmd == cmd {
			s.cmd = nil
			s.done = nil
		}
		s.mu.Unlock()
	}()
	logger.Logger.WithFields(logrus.Fields{"pid": pid, "data_dir": s.dataDir, "log": logPath}).Info("glcli signer spawned")
	select {
	case <-done:
		msg := strings.TrimSpace(greenlight.SanitizeLogText(readFrom(logPath, logStart, 64<<10)))
		if len(msg) > 2000 {
			msg = msg[len(msg)-2000:]
		}
		return fmt.Errorf("signer exited immediately after spawn: %s", msg)
	case <-time.After(800 * time.Millisecond):
	}
	return nil
}

// processAlive reports whether the exact process we spawned is running.
// Liveness is tracked through the process handle and its exit channel,
// never through the pid file (pids get reused).
func (s *GreenlightSignerService) processAlive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.isRunningLocked()
}

func (s *GreenlightSignerService) isRunningLocked() bool {
	if s.done == nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

func writePidFile(path string, pid int) error {
	tmp := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(pid)), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (s *GreenlightSignerService) killSigner() {
	s.mu.Lock()
	cmd, done := s.cmd, s.done
	s.mu.Unlock()
	if cmd == nil || cmd.Process == nil || done == nil {
		return
	}
	pgid := cmd.Process.Pid
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		<-done
	}
	_ = os.Remove(s.pidPath)
}

// readFrom returns the file's content from offset start, at most the last
// max bytes of it.
func readFrom(path string, start, max int64) string {
	f, err := os.Open(path) // #nosec G304 -- signer data dir
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	if st.Size()-start > max {
		start = st.Size() - max
	}
	if start < 0 || start > st.Size() {
		start = 0
	}
	buf := make([]byte, st.Size()-start)
	n, _ := f.ReadAt(buf, start)
	return string(buf[:n])
}

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}
