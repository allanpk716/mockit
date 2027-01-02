package setup

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"mockit/internal/upgrade"
)

func installAgentSkill(agent Agent, root string, dryRun bool, opts *Options) error {
	if root == "" {
		return fmt.Errorf("技能目录未配置")
	}
	path := upgrade.SkillPath(root)
	if b, err := os.ReadFile(path); err == nil && bytes.Equal(b, opts.SkillMD) {
		fmt.Fprintf(opts.Stdout, "✓ %s 技能:已配置(%s)\n", AgentTitle(agent), path)
		return nil
	}
	if dryRun {
		fmt.Fprintf(opts.Stdout, "· %s 技能:将写入 %s\n", AgentTitle(agent), path)
		return nil
	}
	if _, err := upgrade.InstallSkill(root, opts.SkillMD); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "✓ %s 技能:已写入 %s\n", AgentTitle(agent), path)
	return nil
}

// sameSkillPath 判断两个技能路径是否指向同一处。显式软链是用户把两套
// agent 技能指到同一份的常见做法,此时只写一次,避免同内容重复落盘。
func sameSkillPath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true
	}
	ra, aerr := filepath.EvalSymlinks(a)
	rb, berr := filepath.EvalSymlinks(b)
	if aerr != nil || berr != nil {
		return false
	}
	return filepath.Clean(ra) == filepath.Clean(rb)
}
