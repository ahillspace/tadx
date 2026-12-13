package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/ahillspace/tadx/internal/cli/clierr"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// StartupConfigPath selects the configuration before default path resolution
// and before Cobra parses flags, so early failures use the same result store.
func StartupConfigPath(args []string, path string) string {
	for i, token := range args {
		if token == "--" {
			break
		}
		name, value, attached := strings.Cut(token, "=")
		if name != "--config" && name != "--"+flagLongAliases["config"] {
			continue
		}
		if !attached {
			if i+1 == len(args) {
				continue
			}
			value = args[i+1]
			if len(value) > 1 && strings.HasPrefix(value, "-") {
				continue // ValidateArguments rejects ambiguous separate values.
			}
		}
		if value != "" {
			path = value
		}
	}
	return path
}

// ValidateArguments rejects ambiguous separate flag values before Cobra can
// consume a following option as data. Explicit --flag=value remains available
// when a value intentionally starts with a dash.
func ValidateArguments(command *cobra.Command, args []string) error {
	if command == nil {
		return nil
	}
	for index := 0; index < len(args); index++ {
		token := args[index]
		if token == "--" {
			break
		}
		flag, separate := argumentFlag(command, token)
		if flag == nil || !separate || flag.NoOptDefVal != "" {
			continue
		}
		if index+1 == len(args) {
			continue // Cobra reports the missing value.
		}
		value := args[index+1]
		if len(value) > 1 && strings.HasPrefix(value, "-") && !validNegativeNumber(flag, value) {
			cause := fmt.Errorf("--%s requires a value; use --%s=<value> for an intentional value beginning with '-'", flag.Name, flag.Name)
			return withUsageRecovery(command, clierr.Usage(command.CommandPath(), cause))
		}
		index++
	}
	return nil
}

func argumentFlag(command *cobra.Command, token string) (*pflag.Flag, bool) {
	if strings.HasPrefix(token, "--") {
		name, _, attached := strings.Cut(token[2:], "=")
		if name == "" {
			return nil, false
		}
		return command.Flag(name), !attached
	}
	if len(token) > 1 && token[0] == '-' {
		for index := 1; index < len(token); index++ {
			name := token[index : index+1]
			flag := command.Flags().ShorthandLookup(name)
			if flag == nil {
				flag = command.PersistentFlags().ShorthandLookup(name)
			}
			if flag == nil {
				flag = command.InheritedFlags().ShorthandLookup(name)
			}
			if flag == nil {
				return nil, false // Cobra reports unknown shorthand flags.
			}
			if flag.NoOptDefVal == "" || index == len(token)-1 || token[index+1] == '=' {
				return flag, index == len(token)-1
			}
		}
	}
	return nil, false
}

func validNegativeNumber(flag *pflag.Flag, value string) bool {
	if len(value) < 2 || value[0] != '-' {
		return false
	}
	switch flag.Value.Type() {
	case "int", "int8", "int16", "int32", "int64", "float32", "float64":
		_, err := strconv.ParseFloat(value, 64)
		return err == nil
	default:
		return false
	}
}
