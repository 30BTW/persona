package supervisequeue

// SigReview is the signal that the work looks finished and needs review.
const SigReview = "review"

// SigUnjudged is the signal that the agents stopped but the judge could not say whether the work is finished.
const SigUnjudged = "unjudged"
