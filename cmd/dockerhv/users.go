package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"dockerhv/internal/auth"
)

const userUsage = `usage:
  dockerhv user add <name> [--role admin|operator]
  dockerhv user passwd <name>
  dockerhv user role <name> --role admin|operator
  dockerhv user del <name>
  dockerhv user list
Common flag: --config <path to config.json> (users.json lives next to it).
Users only matter in service mode (--service).`

// runUser manages service mode's users.json. Passwords are only ever read
// from the terminal (or stdin when piped), never from the command line,
// where they would end up in shell history and the process list.
func runUser(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("%s", userUsage)
	}
	cmd := args[0]
	fs := flag.NewFlagSet("user "+cmd, flag.ContinueOnError)
	configPath := fs.String("config", filepath.Join(filepath.Dir(defaultVMsDir()), "config.json"), "path to config.json")
	roleName := fs.String("role", string(auth.RoleAdmin), "admin or operator (add, role)")
	var name string
	rest := args[1:]
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		name, rest = rest[0], rest[1:]
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if name == "" && fs.NArg() > 0 {
		name = fs.Arg(0)
	}

	path := auth.UsersPath(*configPath)
	switch cmd {
	case "list":
		users, err := auth.LoadUsers(path)
		if err != nil {
			return err
		}
		for _, u := range users.List() {
			fmt.Printf("%-20s %s\n", u.Name, u.Role)
		}
		return nil
	case "add":
		role, err := auth.ParseRole(*roleName)
		if err != nil {
			return err
		}
		if err := auth.ValidateUserName(name); err != nil {
			return err
		}
		pw, err := readNewPassword()
		if err != nil {
			return err
		}
		if err := auth.Update(path, func(u *auth.Users) error { return u.Add(name, role, pw) }); err != nil {
			return err
		}
		fmt.Printf("user %s (%s) added to %s\n", name, role, path)
		return nil
	case "passwd":
		if name == "" {
			return fmt.Errorf("%s", userUsage)
		}
		pw, err := readNewPassword()
		if err != nil {
			return err
		}
		if err := auth.Update(path, func(u *auth.Users) error { return u.SetPassword(name, pw) }); err != nil {
			return err
		}
		fmt.Printf("password of %s changed\n", name)
		return nil
	case "role":
		given := false
		fs.Visit(func(f *flag.Flag) { given = given || f.Name == "role" })
		if name == "" || !given {
			return fmt.Errorf("%s", userUsage)
		}
		role, err := auth.ParseRole(*roleName)
		if err != nil {
			return err
		}
		if err := auth.Update(path, func(u *auth.Users) error { return u.SetRole(name, role) }); err != nil {
			return err
		}
		fmt.Printf("%s is now %s\n", name, role)
		return nil
	case "del":
		if name == "" {
			return fmt.Errorf("%s", userUsage)
		}
		if err := auth.Update(path, func(u *auth.Users) error { return u.Delete(name) }); err != nil {
			return err
		}
		fmt.Printf("user %s deleted\n", name)
		return nil
	}
	return fmt.Errorf("unknown user command %q\n%s", cmd, userUsage)
}

func readNewPassword() (string, error) {
	in := bufio.NewReader(os.Stdin)
	pw, err := readPassword(in, "Password: ")
	if err != nil {
		return "", err
	}
	again, err := readPassword(in, "Repeat password: ")
	if err != nil {
		return "", err
	}
	if pw != again {
		return "", fmt.Errorf("passwords don't match")
	}
	return pw, nil
}

// readPassword turns terminal echo off with stty; when stdin isn't a
// terminal (piped) stty fails and the line is just read.
func readPassword(in *bufio.Reader, prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	off := exec.Command("stty", "-echo")
	off.Stdin = os.Stdin
	echoOff := off.Run() == nil
	line, err := in.ReadString('\n')
	if echoOff {
		on := exec.Command("stty", "echo")
		on.Stdin = os.Stdin
		on.Run()
		fmt.Fprintln(os.Stderr)
	}
	if err != nil && line == "" {
		return "", fmt.Errorf("reading password: %w", err)
	}
	return strings.TrimRight(line, "\r\n"), nil
}
