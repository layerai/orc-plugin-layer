// Package review names the jobs of assets a person approves in Layer.
//
// orc follows a job by the string the plugin gives it, and passes nothing else
// to Poll and Cancel, so the job carries what they need:
//
//	<inference>                           a plain run, as before reviews
//	review/<inference>/<session>/<node>   a run whose files a person approves
//	slot/<slot>                           files orc has, offered for approval
//
// A run's slot is opened once the run is done, so nobody is asked to approve
// before there is something to approve. The slot's ref is the job, which makes
// opening it again return the same slot.
package review

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// Kind is what a job follows.
type Kind int

const (
	// Run is a plain inference, with no review.
	Run Kind = iota
	// ReviewedRun is an inference whose files a person approves.
	ReviewedRun
	// Slot is a slot that offers files orc already has.
	Slot
)

// Job is a parsed job.
type Job struct {
	Kind Kind
	// Inference is the run, for Run and ReviewedRun.
	Inference uuid.UUID
	// Session is the run's session in the Layer app, uuid.Nil when it has none.
	Session uuid.UUID
	// Node is the asset the run makes, for ReviewedRun.
	Node string
	// Slot is the slot, for Slot.
	Slot uuid.UUID
}

// ReviewedRunJob names a run whose files a person approves.
func ReviewedRunJob(inference, session uuid.UUID, node string) string {
	s := "-"
	if session != uuid.Nil {
		s = session.String()
	}

	return fmt.Sprintf("review/%s/%s/%s", inference, s, node)
}

// SlotJob names a slot that offers files orc already has.
func SlotJob(slot uuid.UUID) string {
	return "slot/" + slot.String()
}

// Parse reads a job the plugin named.
func Parse(job string) (Job, error) {
	if id, err := uuid.Parse(job); err == nil {
		return Job{Kind: Run, Inference: id}, nil
	}

	if rest, ok := strings.CutPrefix(job, "slot/"); ok {
		id, err := uuid.Parse(rest)
		if err != nil {
			return Job{}, fmt.Errorf("job %q names no Layer slot", job)
		}
		return Job{Kind: Slot, Slot: id}, nil
	}

	if rest, ok := strings.CutPrefix(job, "review/"); ok {
		parts := strings.SplitN(rest, "/", 3)
		if len(parts) == 3 && parts[2] != "" {
			inference, err := uuid.Parse(parts[0])
			if err == nil {
				j := Job{Kind: ReviewedRun, Inference: inference, Node: parts[2]}
				if parts[1] == "-" {
					return j, nil
				}
				if j.Session, err = uuid.Parse(parts[1]); err == nil {
					return j, nil
				}
			}
		}
	}

	return Job{}, fmt.Errorf("job %q is not a Layer inference or slot", job)
}

// SlotRef is the ref of the slot that offers files orc already has for a
// node: the same files for the same node give the same slot while it is open.
func SlotRef(node string, files []uuid.UUID) string {
	h := sha256.New()
	h.Write([]byte(node))
	for _, f := range files {
		h.Write([]byte("\n" + f.String()))
	}

	return "orc/" + hex.EncodeToString(h.Sum(nil)[:16])
}

// Message is what orc shows next to the slot's link.
func Message(node string) string {
	return "Approve " + node + " in Layer"
}

// Description is what Layer shows on the slot.
func Description(node string) string {
	return "orc waits for one of these files to build what is made from " + node +
		". Approve one, or make another in the session and approve that."
}
