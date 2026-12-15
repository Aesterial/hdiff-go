package hdiffgo

import "errors"

var (
	ErrUnsupported     error = errors.New("unsupported operation")
	ErrInvalidArgument error = errors.New("invalid arguments")
	ErrInvalidConfig   error = errors.New("invalid configuration")
	ErrIntOverflow     error = errors.New("integer overflow")
	ErrValueOverflow   error = errors.New("value overflow")
	ErrUnexpectedEOD   error = errors.New("unexpected end of data")
	ErrOutOfBounds     error = errors.New("value is out of bounds")
)
