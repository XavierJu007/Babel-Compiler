package evalrun

import (
	"math"
	"strings"
)

const wilsonZ95 = 1.959963984540054

// ConfidenceInterval95 represents a two-sided 95% confidence interval.
type ConfidenceInterval95 struct {
	Lower  float64 `json:"lower"`
	Upper  float64 `json:"upper"`
	Method string  `json:"method"`
}

// PairedScenarioComparison reports the paired A vs D 2x2 confusion matrix and regression
// analytics for a single scenario strictly over the shared Case ID intersection.
type PairedScenarioComparison struct {
	Scenario        string                `json:"scenario"`
	PairedCases     int                   `json:"paired_cases"`
	BothPass        int                   `json:"both_pass"`
	APassDFail      int                   `json:"a_pass_d_fail"`
	AFailDPass      int                   `json:"a_fail_d_pass"`
	BothFail        int                   `json:"both_fail"`
	RegressionCount int                   `json:"regression_count"`
	SuccessDelta    float64               `json:"success_delta"`
	DeltaCI95       *ConfidenceInterval95 `json:"delta_ci_95,omitempty"`
}

// PairedArmComparison captures Section 13.4 paired A vs D confusion matrix,
// per-scenario regression counts, paired deltas, and 95% Wilson/Newcombe confidence intervals.
type PairedArmComparison struct {
	BaselineArm              string                     `json:"baseline_arm"`
	CandidateArm             string                     `json:"candidate_arm"`
	TotalCases               int                        `json:"total_cases"`
	PairedCases              int                        `json:"paired_cases"`
	PairedCoverageRate       float64                    `json:"paired_coverage_rate"`
	Complete                 bool                       `json:"complete"`
	BothPass                 int                        `json:"both_pass"`
	APassDFail               int                        `json:"a_pass_d_fail"`
	AFailDPass               int                        `json:"a_fail_d_pass"`
	BothFail                 int                        `json:"both_fail"`
	RegressionCount          int                        `json:"regression_count"`
	RegressionRate           float64                    `json:"regression_rate"`
	BaselineSuccessRate      float64                    `json:"baseline_success_rate"`
	CandidateSuccessRate     float64                    `json:"candidate_success_rate"`
	TaskSuccessDelta         float64                    `json:"task_success_delta"`
	BaselineWilsonCI95       *ConfidenceInterval95      `json:"baseline_wilson_ci_95,omitempty"`
	CandidateWilsonCI95      *ConfidenceInterval95      `json:"candidate_wilson_ci_95,omitempty"`
	SuccessDeltaCI95         *ConfidenceInterval95      `json:"success_delta_ci_95,omitempty"`
	RegressionRateCI95       *ConfidenceInterval95      `json:"regression_rate_ci_95,omitempty"`
	NetCostDeltaUSD             float64                    `json:"net_cost_delta_usd"`
	NetSavingsUSD               float64                    `json:"net_savings_usd"`
	GrossUpstreamSavingsUSD     float64                    `json:"gross_upstream_savings_usd"`
	OperatingCostObserved       bool                       `json:"operating_cost_observed"`
	OperatingCostBasis          string                     `json:"operating_cost_basis,omitempty"`
	ArmResidualOperatingCostUSD float64                    `json:"arm_residual_operating_cost_usd,omitempty"`
	GrossUpstreamSavingsOnly    bool                       `json:"gross_upstream_savings_only,omitempty"`
	InfrastructureErrorCases    int                        `json:"infrastructure_error_cases"`
	TokenSavingsRate            float64                    `json:"token_savings_rate"`
	UnobservableCases           int                        `json:"unobservable_cases"`
	ByScenario                  []PairedScenarioComparison `json:"by_scenario"`
}

type pairedArmIntersection struct {
	pairedCases        int
	infraErrorCases    int
	pairedCostBase     float64
	pairedCostCand     float64
	pairedUpstreamBase float64
	pairedUpstreamCand float64
	pairedOrigTokens   int64
	pairedEffTokens    int64
	pairedSuccessA     int
	pairedSuccessX     int
}

func obsUpstreamCostUSD(obs BenchmarkArmObservation, pricing BenchmarkPricing) float64 {
	return float64(obs.EffectiveTokens) * pricing.ConsumerInputUSDPer1M / 1e6
}

func obsOperatingCostUSD(obs BenchmarkArmObservation, pricing BenchmarkPricing) (compUSD, valUSD float64) {
	// R4-P2-10: Respect explicit observed $0.00 cost (ObservedCompilerCostKnown) without
	// overwriting it with paid default benchmark rates.
	if obs.ObservedCompilerCostKnown || obs.ObservedCompilerCostUSD > 0 {
		compUSD = obs.ObservedCompilerCostUSD
	} else {
		compUSD = (float64(obs.CompilerInputTokens)*pricing.CompilerInputUSDPer1M + float64(obs.CompilerOutputTokens)*pricing.CompilerOutputUSDPer1M) / 1e6
	}
	if obs.ObservedValidatorCostKnown || obs.ObservedValidatorCostUSD > 0 {
		valUSD = obs.ObservedValidatorCostUSD
	} else {
		valUSD = (float64(obs.ValidatorInputTokens)*pricing.ValidatorInputUSDPer1M + float64(obs.ValidatorOutputTokens)*pricing.ValidatorOutputUSDPer1M) / 1e6
	}
	return compUSD, valUSD
}

func obsNetCostUSD(obs BenchmarkArmObservation, pricing BenchmarkPricing) float64 {
	up := obsUpstreamCostUSD(obs, pricing)
	comp, val := obsOperatingCostUSD(obs, pricing)
	return up + comp + val
}

func isInfrastructureErrorObservation(obs BenchmarkArmObservation, ok bool) bool {
	return ok && !obs.SkippedByBudget && strings.TrimSpace(obs.Error) != ""
}

func isCompletedArmObservation(obs BenchmarkArmObservation, ok bool) bool {
	return ok && !obs.SkippedByBudget && strings.TrimSpace(obs.Error) == ""
}

// pairedBaselineOrigTokens aligns the baseline token denominator strictly on the same
// full-request measurement basis as obsCand when baseline bypass lacked provider usage
// while candidate received full-request proxy token headers.
func pairedBaselineOrigTokens(obsBase, obsCand BenchmarkArmObservation) int {
	if obsCand.TokenBasis != "" && obsBase.TokenBasis != "" && obsCand.TokenBasis != obsBase.TokenBasis && obsCand.OriginalTokens > 0 {
		return obsCand.OriginalTokens
	}
	if obsCand.OriginalTokens > 0 {
		return obsCand.OriginalTokens
	}
	return obsBase.OriginalTokens
}

func pairedBaselineUpstreamCostUSD(obsBase, obsCand BenchmarkArmObservation, pricing BenchmarkPricing) float64 {
	if obsCand.TokenBasis != "" && obsBase.TokenBasis != "" && obsCand.TokenBasis != obsBase.TokenBasis && obsCand.OriginalTokens > 0 {
		return float64(obsCand.OriginalTokens) * pricing.ConsumerInputUSDPer1M / 1e6
	}
	return obsUpstreamCostUSD(obsBase, pricing)
}

func computePairedIntersectionForArm(observations []BenchmarkCaseObservation, arm string, pricing BenchmarkPricing) pairedArmIntersection {
	var out pairedArmIntersection
	seen := make(map[string]bool, len(observations))
	for _, row := range observations {
		if row.CaseID != "" {
			if seen[row.CaseID] {
				continue
			}
			seen[row.CaseID] = true
		}
		obsA, okA := row.Arms["A"]
		obsX, okX := row.Arms[arm]
		if isInfrastructureErrorObservation(obsA, okA) || isInfrastructureErrorObservation(obsX, okX) {
			out.infraErrorCases++
			continue
		}
		if !isCompletedArmObservation(obsA, okA) || !isCompletedArmObservation(obsX, okX) {
			continue
		}
		out.pairedCases++
		baseUp := pairedBaselineUpstreamCostUSD(obsA, obsX, pricing)
		baseComp, baseVal := obsOperatingCostUSD(obsA, pricing)
		candUp := obsUpstreamCostUSD(obsX, pricing)
		candComp, candVal := obsOperatingCostUSD(obsX, pricing)
		out.pairedUpstreamBase += baseUp
		out.pairedUpstreamCand += candUp
		out.pairedCostBase += baseUp + baseComp + baseVal
		out.pairedCostCand += candUp + candComp + candVal
		origTok := pairedBaselineOrigTokens(obsA, obsX)
		out.pairedOrigTokens += int64(origTok)
		out.pairedEffTokens += int64(obsX.EffectiveTokens)
		if obsA.Grade.TaskSuccess {
			out.pairedSuccessA++
		}
		if obsX.Grade.TaskSuccess {
			out.pairedSuccessX++
		}
	}
	return out
}

// wilsonCI95 computes the exact two-sided 95% Wilson score interval for k / n.
func wilsonCI95(k, n int) *ConfidenceInterval95 {
	if n <= 0 {
		return nil
	}
	z2 := wilsonZ95 * wilsonZ95
	nf := float64(n)
	p := float64(k) / nf
	denom := 1.0 + z2/nf
	center := (p + z2/(2.0*nf)) / denom
	half := (wilsonZ95 * math.Sqrt((p*(1.0-p)+z2/(4.0*nf))/nf)) / denom
	return &ConfidenceInterval95{
		Lower:  roundRate(math.Max(0.0, center-half)),
		Upper:  roundRate(math.Min(1.0, center+half)),
		Method: "wilson_95",
	}
}

// pairedDiffCI95 computes Newcombe's Method 10 paired Wilson 95% confidence interval
// for the paired proportion difference p_D - p_A = (aFailDPass - aPassDFail) / n.
func pairedDiffCI95(bothPass, aPassDFail, aFailDPass, bothFail int) *ConfidenceInterval95 {
	n := bothPass + aPassDFail + aFailDPass + bothFail
	if n <= 0 {
		return nil
	}
	nf := float64(n)
	pD := float64(bothPass+aFailDPass) / nf
	pA := float64(bothPass+aPassDFail) / nf
	ciD := wilsonCI95(bothPass+aFailDPass, n)
	ciA := wilsonCI95(bothPass+aPassDFail, n)

	a, b, c, d := float64(bothPass), float64(aPassDFail), float64(aFailDPass), float64(bothFail)
	denom := (a + b) * (c + d) * (a + c) * (b + d)
	phi := 0.0
	if denom > 0 {
		num := a*d - b*c
		if num > 0 {
			phi = math.Max(0.0, num-nf/2.0) / math.Sqrt(denom)
		} else {
			phi = num / math.Sqrt(denom)
		}
		if phi > 1.0 {
			phi = 1.0
		} else if phi < -1.0 {
			phi = -1.0
		}
	}

	dlD := pD - ciD.Lower
	duD := ciD.Upper - pD
	dlA := pA - ciA.Lower
	duA := ciA.Upper - pA

	deltaLow := math.Sqrt(math.Max(0.0, dlD*dlD-2.0*phi*dlD*duA+duA*duA))
	deltaHigh := math.Sqrt(math.Max(0.0, dlA*dlA-2.0*phi*dlA*duD+duD*duD))

	lower := math.Max(-1.0, (pD-pA)-deltaLow)
	upper := math.Min(1.0, (pD-pA)+deltaHigh)
	return &ConfidenceInterval95{
		Lower:  roundRate(lower),
		Upper:  roundRate(upper),
		Method: "newcombe_paired_wilson_95",
	}
}

// ComputePairedArmComparison computes the strict Case-ID-intersected confusion matrix,
// per-scenario regression counts, paired cost/token deltas, and 95% confidence intervals
// between baselineArm (typically "A") and candidateArm (typically "D").
func ComputePairedArmComparison(observations []BenchmarkCaseObservation, baselineArm, candidateArm string, pricing BenchmarkPricing) *PairedArmComparison {
	scMap := make(map[string]*PairedScenarioComparison, len(BenchmarkScenarios))
	var (
		bothPass, aPassDFail, aFailDPass, bothFail int
		unobservableCases                          int
		infraErrorCases                            int
		observedCandCount                          int
		pairedCostBase, pairedCostCand             float64
		pairedUpBase, pairedUpCand                 float64
		pairedOrigTok, pairedEffTok                int64
	)

	seen := make(map[string]bool, len(observations))
	totalCases := 0
	for _, row := range observations {
		if row.CaseID != "" {
			if seen[row.CaseID] {
				continue
			}
			seen[row.CaseID] = true
		}
		totalCases++

		obsBase, okBase := row.Arms[baselineArm]
		obsCand, okCand := row.Arms[candidateArm]
		if isInfrastructureErrorObservation(obsBase, okBase) || isInfrastructureErrorObservation(obsCand, okCand) {
			infraErrorCases++
			continue
		}
		if !isCompletedArmObservation(obsBase, okBase) || !isCompletedArmObservation(obsCand, okCand) {
			continue
		}
		if obsCand.OperatingCostObserved {
			observedCandCount++
		}

		sc := scMap[row.Scenario]
		if sc == nil {
			sc = &PairedScenarioComparison{Scenario: row.Scenario}
			scMap[row.Scenario] = sc
		}
		sc.PairedCases++

		baseOK := obsBase.Grade.TaskSuccess
		candOK := obsCand.Grade.TaskSuccess
		switch {
		case baseOK && candOK:
			bothPass++
			sc.BothPass++
		case baseOK && !candOK:
			aPassDFail++
			sc.APassDFail++
			sc.RegressionCount++
		case !baseOK && candOK:
			aFailDPass++
			sc.AFailDPass++
		default:
			bothFail++
			sc.BothFail++
		}

		if obsCand.Grade.ConstraintsUnobservable > 0 {
			unobservableCases++
		}
		baseUp := pairedBaselineUpstreamCostUSD(obsBase, obsCand, pricing)
		baseComp, baseVal := obsOperatingCostUSD(obsBase, pricing)
		candUp := obsUpstreamCostUSD(obsCand, pricing)
		candComp, candVal := obsOperatingCostUSD(obsCand, pricing)
		pairedUpBase += baseUp
		pairedUpCand += candUp
		pairedCostBase += baseUp + baseComp + baseVal
		pairedCostCand += candUp + candComp + candVal
		origTok := pairedBaselineOrigTokens(obsBase, obsCand)
		pairedOrigTok += int64(origTok)
		pairedEffTok += int64(obsCand.EffectiveTokens)
	}

	pairedCases := bothPass + aPassDFail + aFailDPass + bothFail
	allObserved := pairedCases > 0 && observedCandCount == pairedCases
	comp := &PairedArmComparison{
		BaselineArm:              baselineArm,
		CandidateArm:             candidateArm,
		TotalCases:               totalCases,
		PairedCases:              pairedCases,
		Complete:                 totalCases > 0 && pairedCases == totalCases && infraErrorCases == 0,
		BothPass:                 bothPass,
		APassDFail:               aPassDFail,
		AFailDPass:               aFailDPass,
		BothFail:                 bothFail,
		RegressionCount:          aPassDFail,
		OperatingCostObserved:    allObserved,
		InfrastructureErrorCases: infraErrorCases,
		UnobservableCases:        unobservableCases,
	}
	if allObserved {
		comp.OperatingCostBasis = OperatingCostBasisRequestLedger
	}
	if totalCases > 0 {
		comp.PairedCoverageRate = roundRate(float64(pairedCases) / float64(totalCases))
	}
	if pairedCases > 0 {
		comp.BaselineSuccessRate = roundRate(float64(bothPass+aPassDFail) / float64(pairedCases))
		comp.CandidateSuccessRate = roundRate(float64(bothPass+aFailDPass) / float64(pairedCases))
		comp.TaskSuccessDelta = roundRate(float64(aFailDPass-aPassDFail) / float64(pairedCases))
		comp.RegressionRate = roundRate(float64(aPassDFail) / float64(pairedCases))
		comp.BaselineWilsonCI95 = wilsonCI95(bothPass+aPassDFail, pairedCases)
		comp.CandidateWilsonCI95 = wilsonCI95(bothPass+aFailDPass, pairedCases)
		comp.SuccessDeltaCI95 = pairedDiffCI95(bothPass, aPassDFail, aFailDPass, bothFail)
		comp.RegressionRateCI95 = wilsonCI95(aPassDFail, pairedCases)
		comp.GrossUpstreamSavingsUSD = roundUSD(pairedUpBase - pairedUpCand)
		comp.NetCostDeltaUSD = roundUSD(pairedCostCand - pairedCostBase)
		comp.NetSavingsUSD = roundUSD(pairedCostBase - pairedCostCand)
		if pairedOrigTok > 0 {
			comp.TokenSavingsRate = roundRate(float64(pairedOrigTok-pairedEffTok) / float64(pairedOrigTok))
		}
	}

	byScenario := make([]PairedScenarioComparison, 0, len(BenchmarkScenarios))
	for _, scName := range BenchmarkScenarios {
		sc := scMap[scName]
		if sc == nil || sc.PairedCases == 0 {
			continue
		}
		sc.SuccessDelta = roundRate(float64(sc.AFailDPass-sc.APassDFail) / float64(sc.PairedCases))
		sc.DeltaCI95 = pairedDiffCI95(sc.BothPass, sc.APassDFail, sc.AFailDPass, sc.BothFail)
		byScenario = append(byScenario, *sc)
	}
	comp.ByScenario = byScenario
	return comp
}
