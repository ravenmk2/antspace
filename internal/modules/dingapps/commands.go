package dingapps

import (
	"strings"
	"unicode"
)

// Commands receive the original argument text so each command can define its own syntax.
type commandAction struct {
	Name         string
	Input        string
	Notice       string
	ResetSession bool
}
type commandHandler func(args string, hasImages bool) commandAction

var commands = map[string]commandHandler{
	"/register": registerGroup,
	"/登记群":      registerGroup,
	"/new":      newSession,
	"/新会话":      newSession,
}

func registerGroup(args string, hasImages bool) commandAction {
	if args != "" || hasImages {
		return commandAction{Name: "register", Notice: "请单独发送 /登记群 或 /register。"}
	}
	return commandAction{Name: "register"}
}

func newSession(args string, hasImages bool) commandAction {
	action := commandAction{Name: "new", Input: args, ResetSession: true}
	if args == "" && !hasImages {
		action.Notice = "已开始新会话。"
	}
	return action
}

func parseCommand(text string, hasImages bool) commandAction {
	if !strings.HasPrefix(text, "/") {
		return commandAction{Input: text}
	}
	name, args := text, ""
	if i := strings.IndexFunc(text, unicode.IsSpace); i >= 0 {
		name, args = text[:i], strings.TrimSpace(text[i:])
	}
	if run, ok := commands[name]; ok {
		return run(args, hasImages)
	}
	return commandAction{Name: "unknown", Notice: "未知命令。使用 /new 开始新会话，或在群中使用 /register 登记群。"}
}
