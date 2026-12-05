package prompts

// DeploymentFailure wakes the supervisor of a task registered on the reporting node.
type DeploymentFailure struct {
	Language                           string
	TodoID, Batch, Stage, Log, Summary string
	PRs                                []string
}

func RenderDeploymentFailure(d DeploymentFailure) string {
	return render("assistant/deployment_failure", d)
}
