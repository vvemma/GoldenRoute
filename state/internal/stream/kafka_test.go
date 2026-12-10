package stream

import (
	"os"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

func TestNewConsumerClientInstanceID(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		env  string
		want string
	}{
		{name: "configured", env: "stated-1", want: "stated-1"},
		{name: "hostname", want: hostname},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("KAFKA_INSTANCE_ID", tt.env)
			cl, err := NewConsumerClient([]string{"localhost:9092"}, "stated")
			if err != nil {
				t.Fatal(err)
			}
			defer cl.Close()
			if got := cl.OptValue(kgo.InstanceID); got != tt.want {
				t.Errorf("InstanceID = %v, want %q", got, tt.want)
			}
			if got := cl.OptValue(kgo.SessionTimeout); got != 10*time.Second {
				t.Errorf("SessionTimeout = %v, want 10s", got)
			}
		})
	}
}
