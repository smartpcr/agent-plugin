package ssh

import (
	"context"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Exec runs the POSIX shell line remote on cfg.Host once, through its own ssh
// child (no helper), feeding it stdin when not nil, and returns what it printed.
// An ssh that fails to connect or to trust the host (exit 255) is
// ssh/connect-failed quoting ssh's stderr; another non-zero exit is ssh/protocol
// quoting the remote's.
func Exec(ctx context.Context, cfg Config, remote string, stdin subprocess.StdinMode) ([]byte, error) {
	cfg, err := cfg.withDefaults()
	if err != nil {
		return nil, err
	}
	env := childEnv(cfg)
	prog, err := sshProgram(cfg, env)
	if err != nil {
		return nil, err
	}
	if stdin == nil {
		stdin = subprocess.StdinData(nil)
	}
	r, err := subprocess.Run(ctx, subprocess.Spec{
		Argv: append([]string{prog}, Command(cfg, remote)...), Env: env, Stdin: stdin,
		Launch: sandbox.Trusted("ssh transport: the operator's OpenSSH client, which reads nothing the model can write"),
	}, subprocess.RunOptions{Grace: 2 * time.Second})
	if err != nil {
		return nil, herr.Wrap(ReasonConnectFailed, err, "run ssh to "+cfg.Host)
	}
	said := strings.TrimSpace(string(r.Stderr.Bytes))
	switch r.ExitCode {
	case 0:
		return r.Stdout.Bytes, nil
	case 255:
		return nil, herr.Newf(ReasonConnectFailed, "ssh to %s failed; ssh said: %s", cfg.Host, said)
	}
	return nil, herr.Newf(ReasonProtocol, "on %s, %q exited %d: %s", cfg.Host, remote, r.ExitCode, said)
}
