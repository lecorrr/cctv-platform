package detection

import (
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
)

// Decode reads a message of the event stream.
func Decode(data []byte) (Detection, error) {
	var msg eventsv1.VehicleDetection
	if err := proto.Unmarshal(data, &msg); err != nil {
		return Detection{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return FromProto(&msg)
}
