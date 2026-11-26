package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
)

func main() {
	action := flag.String("action", "", "Action: apply|clear")
	device := flag.String("device", "eth0", "Network device name")
	delay := flag.String("delay", "50ms", "Delay value when action=apply")
	useSudo := flag.Bool("sudo", true, "Prefix tc command with sudo")
	flag.Parse()

	if *action != "apply" && *action != "clear" {
		fmt.Fprintln(os.Stderr, "-action must be apply or clear")
		os.Exit(1)
	}

	args := []string{"tc", "qdisc"}
	switch *action {
	case "apply":
		args = append(args, "replace", "dev", *device, "root", "netem", "delay", *delay)
	case "clear":
		args = append(args, "del", "dev", *device, "root")
	}

	cmdName := args[0]
	cmdArgs := args[1:]
	if *useSudo {
		cmdName = "sudo"
		cmdArgs = args
	}

	cmd := exec.Command(cmdName, cmdArgs...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "run tc failed: %v\n", err)
		os.Exit(1)
	}
}
