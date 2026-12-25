# What Bittle needs from trak

Three asks from history are open (below); nothing blocks. trak at plateau-1 (`341c3cd`) covers what the host and the modules use: groups that survive a crash whole (`Together`), defaults left out of objects, `List.After`, waits and subscriptions.

## From history, 2026-12-24

Measured on a fresh `trak.Open` of the timing file (10,000 turns of one session among 49 others, 353 MB; `history/timing_test.go`). Nothing blocks; each would buy margin history cannot get by itself.

* **Decode one index node, not the whole line.** A page at a turn reads 9 index lines, each about 130 KB in this file, since every line rewrites the nodes of the 50 sessions' changed lists; `File.index` parses the whole line (`parseIndex(r, firstRecord, false)`) to give `inode` one node. Of the 9, five hold only a branch node (the prompts', messages' and inbox's 256- and 4,096-row nodes), and history needs all three lists, so it cannot read fewer. Asked: `inode` decodes only node `r.i`, from the line's node offsets (`starts`), and caches the line's bytes or the node, not the whole parse; and `lineAt` reads a line in one read when the footer before it gives its length (today 16 KB, then the rest). This is what the turn jump among 49 sessions costs, about 1 ms a line on the build machine.
* **`Search` under a path should read only that path's appends.** With `Query.Under`, `Search` still folds and scans every byte of each stretch where the path changed (`prefilter.mayHold(floor, x.Start)`), the other sessions' bytes too, so a text found nowhere costs a full pass over 353 MB: about 0.5 s, against 60 ms alone in a 56 MB file. Asked: when `Under` is set, test only the bodies of the stretch's appends under it (its `segment` gives their `Start` and `Footer`), so a session's search costs its own bytes.
* **A lower bound for `Search`.** `Query.Before` continues a search, but nothing bounds it from below or reports where it got to, so a search cannot be done in windows of bounded time: a rare text reads to the start of the file before it can answer. Asked: `Query.After` (only versions after it), or a callback per stretch passed, so history can answer "no more matches after version V, so far" within a budget and the chat can ask for the next window.

## From the minimal harness, 2026-12-20

Nothing blocks. These made it longer than it had to be; the first was answered since by trak's groups (`Together`), which `host` uses:

* **No way to append several items as one.** An event and the state after it belong together, but a crash can fall between two appends. `Bulk` groups the writing, but as documented does not promise all or nothing. Recovery copes: 24 kills at different moments all came back.
* **No flag type.** `enum(no, yes)` works. The kernel's state has nine of them.
* **Item to struct by hand.** `Values()` gives strings by name, and each reader parses them again. A helper that fills a Go struct, and one that makes the map for `Append`, would shorten the reading and writing here.
* **Reading a list of objects is many calls.** `Range` with a type switch, then `Values` and `Created` for each item. Values together with the version is what a reader mostly wants.
* **Small events cost more than they hold.** A recorded piece of a reply is 36 bytes of names and values, and takes about 130 in the file with its line and index. A reply of 160 KB in 10,000 pieces made a file of 1.7 MB.
