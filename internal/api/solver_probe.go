package api

import (
	"fuckgpt-go/internal/solver"
)

func init() {
	SolverRunning = solver.IsRunning
}
