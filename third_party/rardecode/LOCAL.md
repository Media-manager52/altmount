# Local copy of rardecode v2.2.4

Upstream: github.com/javi11/rardecode/v2 v2.2.4, unmodified except for:

- `sha1_rar29.go` (new) and `archive15.go`: `calcAes30Params` hashes the way RAR 3.x and 4.x do.
- `volume_number.go` (new): `VolumeNumber` reads the number a RAR 5 volume states about itself, encrypted headers included.
- `archive50.go`: a header whose extra area or extra record states a size past `int` is corrupt instead of a panic.
- `examples/` left out.

Why: RAR overwrites part of its password buffer while hashing. From 29 characters
the key differs from plain SHA-1, so a correct long password gave "bad header crc".
