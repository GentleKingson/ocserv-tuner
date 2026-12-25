package diagnose

import "time"

func Grade(delta time.Duration) string {
	for i, n := range []int{5, 15, 30, 60, 100} {
		if delta <= time.Duration(n)*time.Millisecond {
			return []string{"A+", "A", "B", "C", "D"}[i]
		}
	}
	return "F"
}

func Rank(severity string) int {
	return map[string]int{"info": 1, "low": 2, "medium": 3, "high": 4, "critical": 5}[severity]
}

func Grades(supported []string, findings []Finding) map[string]string {
	result := map[string]string{}
	for _, layer := range supported {
		result[layer] = "A"
	}
	worst := map[string]int{}
	for _, f := range findings {
		rank := Rank(f.Severity)
		if rank > worst[f.Layer] {
			worst[f.Layer] = rank
			result[f.Layer] = []string{"", "A", "B", "C", "D", "F"}[rank]
		}
	}
	return result
}
