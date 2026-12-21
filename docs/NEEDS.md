# What Bittle needs from trak

Nothing is open. trak 2.0 as described in its `docs/INTERFACE.md` covers what the engine uses: lists with removal, opening at any version or time, subscriptions, search, defaults in the schema, and `Bulk` for the generator.

To look at when things run for the first time, since it was only read and compiled so far:

* The cost of `Latest()`: the engine calls it often, several times in each turn.

## From the minimal harness (kernel branch), 2026-12-20

Nothing blocks. These made it longer than it had to be:

* **No way to append several items as one.** An event and the state after it belong together, but a crash can fall between two appends. `Bulk` groups the writing, but as documented does not promise all or nothing. Recovery copes: 24 kills at different moments all came back.
* **No flag type.** `enum(no, yes)` works. The kernel's state has nine of them.
* **Item to struct by hand.** `Values()` gives strings by name, and each reader parses them again. A helper that fills a Go struct, and one that makes the map for `Append`, would shorten the reading and writing here.
* **Reading a list of objects is many calls.** `Range` with a type switch, then `Values` and `Created` for each item. Values together with the version is what a reader mostly wants.
* **Small events cost more than they hold.** A recorded piece of a reply is 36 bytes of names and values, and takes about 130 in the file with its line and index. A reply of 160 KB in 10,000 pieces made a file of 1.7 MB.
