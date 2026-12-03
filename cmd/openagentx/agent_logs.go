package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"openagentx/internal/domain"
)

func runAgentLogs(args []string) int {
	flags := flag.NewFlagSet("agent logs", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "用法：openagentx agent logs AGENT [-f] [-n 100]")
		flags.PrintDefaults()
	}
	follow := flags.Bool("f", false, "持续跟踪 Worker 日志")
	lineCount := "100"
	flags.Func("n", "显示最近的日志条数，默认 100", func(value string) error {
		n, err := strconv.ParseUint(value, 10, 31)
		if err != nil {
			return errors.New("日志条数应为 0 到 2147483647 的十进制整数")
		}
		lineCount = strconv.FormatUint(n, 10)
		return nil
	})

	var agent string
	hasLeadingAgent := len(args) > 0 && !strings.HasPrefix(args[0], "-")
	if hasLeadingAgent {
		agent, args = args[0], args[1:]
	}
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if !hasLeadingAgent && flags.NArg() == 1 {
		agent = flags.Arg(0)
	} else if flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	if err := domain.ValidateIdentifier("agent_id", agent); err != nil || agent != strings.TrimSpace(agent) {
		fmt.Fprintln(os.Stderr, "需要有效的 Agent ID。用法：openagentx agent logs AGENT [-f] [-n 100]")
		return 2
	}

	argv := []string{"journalctl", "--user", "-u", "openagentx-worker@" + agent + ".service"}
	if *follow {
		argv = append(argv, "-f")
	} else {
		argv = append(argv, "--no-pager")
	}
	argv = append(argv, "-n", lineCount)

	// Replace this process so journalctl owns the terminal, signals and exit status.
	path, err := exec.LookPath(argv[0])
	if err == nil {
		err = syscall.Exec(path, argv, os.Environ())
	}
	fmt.Fprintf(os.Stderr, "无法启动 journalctl：%v\n", err)
	return 1
}
