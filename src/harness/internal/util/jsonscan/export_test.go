package jsonscan

// Decoded is how many fields of r have had their decoding started.
func Decoded(r *Reader) int { return r.decoded }
