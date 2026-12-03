// Command stub-plugin is the service:stub-plugin fixture as a real child: a
// protocol v1 plugin (wire/plugin/kit's fake) on its standard input and output.
//
//	-name N -version V   the identity it answers initialize with
//	-text-file F         offer the tool greet, answering with F's text
//	-request M -params P after initialized, send request M with params P, then
//	                     log "stub-plugin: M -> ok|<reason>"
//	-exit-after D        after initialized, wait D and exit with code 3 (a crash)
//	-hang-pings          never answer ping (a hung plugin)
//	-nested T            greet also calls host tool T (host/callTool) and
//	                     appends its answer
//	-env-file F          at start, write the environment to F, NAME=value lines
//	-stderr-env V        at start, print variable V's value to standard error
//	-skill S             provide skill S (skills.provide), its text a heading and one line
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

func main() {
	var name, ver, textFile, request, params string
	flag.StringVar(&name, "name", "stub", "plugin name")
	flag.StringVar(&ver, "version", "1.0.0", "plugin version")
	flag.StringVar(&textFile, "text-file", "", "file greet answers with")
	flag.StringVar(&request, "request", "", "plugin-to-host request to send once initialized")
	flag.StringVar(&params, "params", "{}", "that request's params (JSON)")
	exitAfter := flag.Duration("exit-after", 0, "crash this long after initialized (0: never)")
	hangPings := flag.Bool("hang-pings", false, "never answer ping")
	nested := flag.String("nested", "", "host tool greet calls through host/callTool")
	envFile := flag.String("env-file", "", "file the environment is written to at start")
	stderrEnv := flag.String("stderr-env", "", "variable whose value is printed to stderr at start")
	skillName := flag.String("skill", "", "skill the stub provides")
	flag.Parse()

	if *stderrEnv != "" {
		fmt.Fprintln(os.Stderr, "stub-plugin: token", os.Getenv(*stderrEnv))
	}

	if *envFile != "" {
		if err := os.WriteFile(*envFile, []byte(strings.Join(os.Environ(), "\n")), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "stub-plugin:", err)
			os.Exit(1)
		}
	}

	p := kit.Plugin{Name: plugin.ID(name), Version: ver}
	if *skillName != "" {
		p.Skills = []proto.Skill{{Name: *skillName, Description: "The stub's " + *skillName + " steps."}}
		p.SkillText = map[string]string{*skillName: "# " + *skillName + "\n\nSteps the stub plugin gives for " + *skillName + ".\n"}
	}
	if textFile != "" {
		p.Tools = []proto.Tool{{Name: "greet", Description: "Answers with the greeting file.", InputSchema: json.RawMessage(`{"type":"object"}`)}}
		p.Call = func(ctx context.Context, c *jsonrpc.Conn, _ proto.ToolsCallParams) (proto.CallResult, error) {
			b, err := os.ReadFile(textFile)
			if err != nil {
				return proto.CallResult{}, plugin.Errorf(plugin.ReasonToolError, err.Error())
			}
			out := []proto.Content{{Type: "text", Text: string(b)}}
			if *nested != "" {
				var res proto.CallResult
				if err := c.Call(ctx, plugin.MethodCallTool, proto.CallToolParams{Name: *nested}, &res); err != nil {
					return proto.CallResult{}, err
				}
				out = append(out, res.Content...)
			}
			return proto.CallResult{Content: out}, nil
		}
	}
	if request != "" {
		p.AfterInit = func(ctx context.Context, c *jsonrpc.Conn) {
			outcome := "ok"
			if err := c.Call(ctx, request, json.RawMessage(params), nil); err != nil {
				outcome = err.Error()
				if j := (*jsonrpc.Error)(nil); errors.As(err, &j) {
					outcome = j.Reason + " " + string(j.Details)
				}
			}
			_ = kit.Logf(c, "info", fmt.Sprintf("stub-plugin: %s -> %s", request, outcome))
		}
	}
	if *hangPings {
		p.Ping = func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}
	}
	if *exitAfter > 0 {
		after := p.AfterInit
		p.AfterInit = func(ctx context.Context, c *jsonrpc.Conn) {
			if after != nil {
				after(ctx, c)
			}
			go func() {
				time.Sleep(*exitAfter)
				fmt.Fprintln(os.Stderr, "stub-plugin: crashing as asked")
				os.Exit(3)
			}()
		}
	}
	if err := p.Serve(context.Background(), os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "stub-plugin:", err)
		os.Exit(1)
	}
}
