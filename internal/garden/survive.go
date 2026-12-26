package garden

import "fmt"

// Survives explains in plain words what the garden can lose at the moment, and
// what to do about it.
func Survives(st Status) string {
	voters, working := 0, 0
	perSite := map[string]int{}
	learners := false
	for _, n := range st.Nodes {
		learners = learners || n.Learner
		if !n.Voter {
			continue
		}
		voters++
		if n.Alive && n.Report.ControlReady {
			working++
			perSite[n.Site]++
		}
	}
	majority := voters/2 + 1
	spare := working - majority
	switch {
	case learners:
		return "The garden is preparing another copy of its control plane. Check again in a minute."
	case len(st.Nodes) < 3:
		return "Your garden does not survive losing a server. It needs at least 3 servers for that."
	case voters < 3:
		return "Your garden does not survive losing a server at the moment, because too few servers are connected."
	case spare < 1:
		return "Your garden does not survive losing another server until the missing one is back."
	}
	text := "Your garden survives losing any one server."
	if spare > 1 {
		text = fmt.Sprintf("Your garden survives losing any %d servers.", spare)
	}
	for _, n := range perSite {
		if working-n < majority {
			return text
		}
	}
	return text + " It also survives losing a whole site."
}
