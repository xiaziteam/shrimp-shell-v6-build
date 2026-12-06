package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"xieke/mesh"
)

type meshTags []string

func (t *meshTags) String() string { return strings.Join(*t, ",") }

func (t *meshTags) Set(value string) error {
	*t = append(*t, value)
	return nil
}

type meshRoutes []mesh.Route

func (r *meshRoutes) String() string {
	values := make([]string, 0, len(*r))
	for _, route := range *r {
		values = append(values, net.JoinHostPort(route.Destination, strconv.Itoa(route.Port)))
	}
	return strings.Join(values, ",")
}

func (r *meshRoutes) Set(value string) error {
	destination, portText, err := net.SplitHostPort(value)
	if err != nil {
		return fmt.Errorf("--route 必须是 host:port 或 IP:port：%q", value)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return fmt.Errorf("--route 端口无效：%q", value)
	}
	if destination == "" {
		return fmt.Errorf("--route 目标不能为空：%q", value)
	}
	if addr, err := netip.ParseAddr(destination); err == nil {
		destination = addr.String()
	}
	*r = append(*r, mesh.Route{Destination: destination, Port: port})
	return nil
}

func cmdMesh(args []string, runner mesh.Runner, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("用法：xieke mesh status | xieke mesh plan --tag <tag> --route <host:port> [--allow-exit-node] [--allow-default-route]")
	}
	client := mesh.New(runner)
	switch args[0] {
	case "status":
		if len(args) != 1 {
			return fmt.Errorf("用法：xieke mesh status")
		}
		status, err := client.Status(context.Background())
		if err != nil {
			return err
		}
		return writeMeshJSON(out, status)
	case "plan":
		fs := flag.NewFlagSet("mesh plan", flag.ContinueOnError)
		fs.SetOutput(out)
		var tags meshTags
		var routes meshRoutes
		allowExitNode := fs.Bool("allow-exit-node", false, "允许精确路由经指定 exit node")
		allowDefaultRoute := fs.Bool("allow-default-route", false, "建议 IPv4 默认路由；必须同时允许 exit node")
		fs.Var(&tags, "tag", "允许的节点 tag，可重复")
		fs.Var(&routes, "route", "允许的精确 host:port 或 IP:port，可重复")
		fs.Usage = func() {
			fmt.Fprintln(out, "用法：xieke mesh plan --tag <tag> --route <host:port> [--allow-exit-node] [--allow-default-route]")
			fs.PrintDefaults()
		}
		if err := fs.Parse(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("mesh plan 不接受位置参数：%s", strings.Join(fs.Args(), " "))
		}
		plan, err := client.Plan(context.Background(), mesh.Policy{
			AllowedNodeTags:   tags,
			AllowedRoutes:     routes,
			AllowExitNode:     *allowExitNode,
			AllowDefaultRoute: *allowDefaultRoute,
		})
		if err != nil {
			return err
		}
		return writeMeshJSON(out, plan)
	default:
		return fmt.Errorf("未知 mesh 子命令 %q", args[0])
	}
}

func writeMeshJSON(out io.Writer, value any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return fmt.Errorf("输出 mesh JSON：%w", err)
	}
	return nil
}
