//go:build windows

package sshconn

import (
	"fmt"
	"io"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

const windowsAgentPipe = `\\.\pipe\openssh-ssh-agent`

func dialSSHAgent(timeout time.Duration) (ssh.AuthMethod, io.Closer, error) {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	conn, err := winio.DialPipe(windowsAgentPipe, &timeout)
	if err != nil {
		return nil, nil, fmt.Errorf("connect Windows OpenSSH agent (%s): %w", windowsAgentPipe, err)
	}
	ag := agent.NewClient(conn)
	return ssh.PublicKeysCallback(ag.Signers), conn, nil
}
