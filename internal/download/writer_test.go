package download

import (
	"errors"
	"testing"
)

type partialErrorWriter struct {
	n   int
	err error
}

func (w partialErrorWriter) Write(data []byte) (int, error) {
	return w.n, w.err
}

func TestBoundedWriterReportsPartialWriteBeforeReturningError(t *testing.T) {
	writeErr := errors.New("write failed")
	progressErr := errors.New("progress failed")
	for _, test := range []struct {
		name      string
		remaining int64
	}{
		{name: "within declared size", remaining: 5},
		{name: "exceeds declared size", remaining: 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			var progressValues []int64
			writer := &boundedWriter{
				writer:    partialErrorWriter{n: 2, err: writeErr},
				remaining: test.remaining,
				offset:    7,
				progress: func(offset int64) error {
					progressValues = append(progressValues, offset)
					return progressErr
				},
			}

			n, err := writer.Write([]byte("abcde"))
			if n != 2 || err != writeErr {
				t.Fatalf("Write() = %d, %v; want actual partial write and original error", n, err)
			}
			if writer.offset != 9 || writer.remaining != test.remaining-2 {
				t.Errorf("offset = %d, remaining = %d; want actual written bytes accounted", writer.offset, writer.remaining)
			}
			if len(progressValues) != 1 || progressValues[0] != 9 {
				t.Errorf("progress = %v, want [9]", progressValues)
			}
			if writer.progressErr != progressErr {
				t.Errorf("progress error = %v, want retained %v", writer.progressErr, progressErr)
			}
		})
	}
}
