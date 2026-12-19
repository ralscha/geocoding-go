# Database and query architecture

## Format v1

The single file starts with a 256-byte little-endian header (`GEOCODB1`), format
version 1, feature count, file length, eight section offset/length pairs, section
CRC32C checksums, and a header checksum. Offsets are 64-bit; feature IDs, string
references, and per-feature geometry lengths are 32-bit. A string pool can hold
at most 4 GiB. This is a 64-bit-process format.

| Section | Layout |
| --- | --- |
| Records | 52 bytes per feature for OSM ID and type, flags, admin level, importance, representative point, bounds, geometry offset and length |
| Metadata | 44 bytes per feature at offset `44 * featureID` with eleven interned string references for name, class, type and address fields |
| Geometry | A uint32 path count followed by paths with uint32 point counts and delta-encoded coordinates |
| Terms | Sorted 24-byte dictionary entries with string offset and length, document frequency and posting offset |
| Strings | Deduplicated length-prefixed UTF-8 strings shared by metadata and terms |
| Postings | Each list contains sorted uint32 feature IDs followed by one byte of weight per ID. Lists over 256 entries append the top 100 IDs in rank order followed by their weights |
| Spatial tree | Packed 32-byte bounding-volume nodes with child indices or leaf ranges of up to 16 features |
| Spatial order | uint32 feature IDs in spatial-leaf order |

Coordinates use units of 1e-7 degrees. Each nonempty path starts with an absolute
int32 latitude and longitude. The remaining vertices use signed varint deltas
from the previous vertex. Differences use 64-bit arithmetic to handle jumps
across the antimeridian. Polygon rings omit the repeated closing point.

Each full group of 64 segments begins with an 18-byte header. This contains
the minimum and maximum int32 latitudes including both endpoints, the final
absolute coordinate pair and a uint16 payload length. The payload contains
63 delta pairs. The last vertex comes from the header, so a query can skip
the block and continue at the correct coordinate. A tail of fewer than 64
segments uses just the delta pairs.

The reader memory-maps the database read-only. Opening validates section bounds,
feature offsets, dictionary ordering and spatial structure. `Verify` checks
section CRC32C checksums, posting order, weights and feature IDs. Each returned
result owns its strings and remains valid after the mapping closes.

The builder streams fixed records through a single reusable buffered writer.
It flushes a temporary file beside the destination and publishes it with a
hard link that cannot replace an existing file. Failed builds remove their
temporary file. Directory-entry durability after sudden power loss depends on
the host filesystem.

## Forward queries

After Unicode normalization the reader binary searches the dictionary and
intersects postings from rarest to most common. Monotonic galloping cursors
skip past IDs that cannot match. Feature IDs and weights occupy separate
columns, so seeks only read IDs. A bounded heap retains the best results
by field weight, inverse document frequency, importance and optional proximity.
Latitude separation bounds the best possible proximity bonus. Once the heap
is full, candidates that cannot reach its worst score skip the haversine
calculation. Score ties still use the feature ID.

Unfiltered single-token queries reuse the precomputed ranking for common
terms, including repeated exact words and prefixes expanding to one term.
A prefix covering several terms uses the maximum weight per document. When
an exact filter is present and the term ID ranges are disjoint, the reader
sums their lengths for document frequency and intersects the ranges directly.
Overlapping lists use a merge heap to count each distinct ID once. Only IDs
in the shortest exact list need space in the filtered output. Both paths
preserve full document frequency and ranking.

## Reverse queries

A best-first traversal visits spatial nodes by conservative spherical distance
to their bounding boxes. The current kth result tightens the search radius.
Candidates read geometry directly from mapped bytes. Polygon rings close
implicitly for containment, edge distances and bounding boxes. The latitude
window skips entire blocks that cannot approach the query or cross its
containment ray. For remaining segments, cheap latitude and longitude bounds
reduce trigonometric work while preserving polygon crossings and holes.
Dateline crossings get conservative longitude bounds. Haversine-based corner
bounds avoid precision loss at short distances.

On Go 1.28 with hardware SIMD, a full block that survives the header test
is decoded into two 65-element int32 arrays on the stack. Adjacent loads
compare both endpoints of each segment with a conservatively rounded query
window. A group can be skipped only if every segment misses the window and
none can cross the polygon ray. The same scalar code computes exact distances
and containment for the remaining groups. Short tails, unbounded scans and
features extending more than 90 degrees in longitude from the query use the
scalar loop throughout. The database layout is unchanged.

A typed heap and stack buffer handle spatial visits. Class filters compare the
mapped class directly and only returned results need full metadata. Queries
run concurrently under a shared read lock that coordinates mapping lifetime
with `Close`.

## Import

The first PBF pass collects node coordinates and relevant relation memberships.
The second resolves selected ways. Parallel decoders deliver blocks in input
order and grow their input buffer on demand up to the 32 MiB limit. Each block
supplies a batch of all node coordinates, even when the tag filter keeps no
searchable nodes. Dense decoding reuses the node object for rejected nodes.

The collector sorts up to 1,048,576 coordinates at a time and appends each
ordered batch to the current 16-byte-per-node run. An overlapping batch starts
a new run. Only multiple runs require a merge. Duplicate IDs are rejected.
The importer maps the sorted file and indexes every 256th node to narrow
binary searches. It unmaps and removes the file after resolving ways.

Relations are stitched by matching endpoint node IDs. Ambiguous, incomplete and
nested relations are counted and skipped. Polygon context uses a separate
spatial tree and prepared crossing buckets. The importer keeps features in
chunks of 4,096 pointer-free rows, with interned string IDs, alias ranges and
pre-encoded geometry in separate buffers. Representative points keep full
precision until address enrichment finishes. The builder releases the geometry
buffers before constructing the text index, caches tokenization for up to
500,000 strings and reuses a token-weight map between features.

## Validation

Tests cover PBF import with both node encodings, out-of-order IDs and object
types, reversed relation members, missing nodes, incomplete relations, polygon
holes, antimeridian queries, ranking and intersections, malformed database/PBF
files, cancellation, HTTP validation, and concurrent query/close behavior.
Randomized tests compare spatial results with brute-force evaluation and verify
that segment pruning and common-token rankings preserve results. The root
package also includes Unicode normalization fuzzing and query benchmarks. A
deterministic 128-address workload samples the whole imported file and supports
recording complete search/reverse results for comparison across implementations.
