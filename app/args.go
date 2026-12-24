package app

import (
	"errors"
	"fmt"
	"strings"
)

var errHelp = errors.New("help wanted")

// options are the flags of one command. Each points to where the value goes.
type options struct {
	text map[string]*string // --name value, or --name=value
	on   map[string]*bool   // --name
}

// parse separates flags, which may come anywhere, from the other arguments.
func (o options) parse(args []string) (rest []string, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return append(rest, args[i+1:]...), nil
		}
		if arg == "-h" || arg == "--help" {
			return nil, errHelp
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			rest = append(rest, arg)
			continue
		}
		name, value, joined := strings.Cut(arg, "=")
		if to, ok := o.on[name]; ok && !joined {
			*to = true
			continue
		}
		to, ok := o.text[name]
		if !ok {
			return nil, fmt.Errorf("unknown option %s; see: godrive help", arg)
		}
		if !joined {
			if i++; i == len(args) {
				return nil, fmt.Errorf("%s needs a value", name)
			}
			value = args[i]
		}
		*to = value
	}
	return rest, nil
}
