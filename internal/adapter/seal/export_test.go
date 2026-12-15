package seal

import "errors"

// BreakRandom makes the Sealer's source of randomness fail.
func BreakRandom(s *Sealer) {
	s.rand = func([]byte) (int, error) { return 0, errors.New("no entropy") }
}
