package ingest

import (
	"fmt"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
	"google.golang.org/protobuf/proto"
)

// SubmissionByteLimit is the largest PushResources request body the Exchange
// reads: its transport refuses a longer body before decoding it. The wire
// has no rule for it, so the count bound (EntriesPerSubmission) alone cannot
// keep a submission of large entries under it.
const SubmissionByteLimit = 1 << 20

// addressingAllowance is what LargestSubmission adds for the request fields
// it cannot know when measuring a feed alone: the exchange, tenant and
// caller ids, three domain-sized strings.
const addressingAllowance = 512

// SubmissionBound is how many entries one submission carries: batch when it
// is set, the protocol's bound when it is 0. A batch over the protocol's
// bound, or below zero, is refused, because every submission built from it
// would be refused or empty.
func SubmissionBound(batch int) (int, error) {
	bound, err := EntriesPerSubmission()
	if err != nil {
		return 0, err
	}
	if batch == 0 {
		return bound, nil
	}
	if batch < 0 || batch > bound {
		return 0, fmt.Errorf("batch %d is outside 1-%d, the protocol's bound on entries per submission", batch, bound)
	}
	return batch, nil
}

// SubmissionSize is one planned submission and its encoded size.
type SubmissionSize struct {
	// First and Last are the inclusive 0-based entry indexes it carries.
	First, Last int
	// Bytes is the binary protobuf size of its request, the body the SDK
	// client sends, plus addressingAllowance.
	Bytes int
}

// LargestSubmission splits entries the way PushEntriesInBatches does and
// returns the submission whose encoded request is largest. The size is the
// mapped entries' own, so it already counts what mapping adds, such as the
// copy of the license every term carries.
func LargestSubmission(entries []*forav1.ResourceEntry, batch int) (SubmissionSize, error) {
	bound, err := SubmissionBound(batch)
	if err != nil {
		return SubmissionSize{}, err
	}
	var largest SubmissionSize
	for first := 0; first < len(entries); first += bound {
		last := min(first+bound, len(entries)) - 1
		size := proto.Size(&forav1.PushResourcesRequest{
			Ver:     helpers.ProtocolVersion,
			Entries: entries[first : last+1],
		}) + addressingAllowance
		if size > largest.Bytes {
			largest = SubmissionSize{First: first, Last: last, Bytes: size}
		}
	}
	return largest, nil
}
