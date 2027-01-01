package setup

import (
	"bytes"
	"os/exec"
)

func runCommand(name string, args ...string) (string, string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.SysProcAttr = procAttr()
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}
