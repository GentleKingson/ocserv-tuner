package cli

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

var symptoms = []struct{ key, en, zh string }{
	{"download", "Slow downloads", "下载慢"}, {"upload", "Slow uploads", "上传慢"}, {"latency", "High latency", "交互卡顿"}, {"load", "Slow under load", "满载延迟"}, {"drop", "Disconnects", "断流"}, {"sleep", "Failure after sleep", "锁屏失联"}, {"sites", "Some sites fail", "部分网站异常"}, {"offline", "No Internet", "无法上网"}, {"users", "Multi-user slowdown", "多人争用"}, {"dtls", "DTLS unavailable", "DTLS 异常"}, {"peak", "Peak hours", "晚高峰"}, {"all", "All checks", "全面检查"},
}

func menu(in io.Reader, out io.Writer, zh bool) (string, string, error) {
	reader := bufio.NewScanner(in)
	choice := func() (int, error) {
		if !reader.Scan() {
			if reader.Err() != nil {
				return 0, reader.Err()
			}
			return 0, nil
		}
		return strconv.Atoi(strings.TrimSpace(reader.Text()))
	}
	fmt.Fprintln(out, msg(zh, "1 Status  2 Diagnose  3 Symptoms  4 Smart plan  5 Guided  6 Custom  0 Exit", "1 状态  2 诊断  3 症状向导  4 智能计划  5 辅助  6 自定义  0 退出"))
	n, e := choice()
	if e != nil {
		return "", "", e
	}
	switch n {
	case 0:
		return "", "", nil
	case 1:
		return "status", "", nil
	case 2:
		return "diagnose", "", nil
	case 4:
		return "plan", "auto", nil
	case 6:
		fmt.Fprintln(out, msg(zh, "Module (ocserv, transport, queue, resource)", "模块 (ocserv, transport, queue, resource)"))
		if !reader.Scan() {
			return "", "", io.ErrUnexpectedEOF
		}
		module := strings.TrimSpace(reader.Text())
		fmt.Fprintln(out, msg(zh, "Trial key=value (preview only)", "试用参数 key=value（仅预览）"))
		if !reader.Scan() {
			return "", "", io.ErrUnexpectedEOF
		}
		return "plan", module + ":" + strings.TrimSpace(reader.Text()), nil
	case 5:
		fmt.Fprintln(out, "1 balanced  2 throughput  3 latency  4 stability")
		n, e = choice()
		if e == nil && n >= 1 && n <= 4 {
			return "plan", []string{"balanced", "throughput", "latency", "stability"}[n-1], nil
		}
	case 3:
		for i, s := range symptoms {
			fmt.Fprintln(out, i+1, msg(zh, s.en, s.zh))
		}
		n, e = choice()
		if e == nil && n >= 1 && n <= len(symptoms) {
			return "diagnose", symptoms[n-1].key, nil
		}
	}
	return "", "", fmt.Errorf("%s", msg(zh, "invalid selection", "选项无效"))
}
