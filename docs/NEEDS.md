# What Bittle needs from trak

Nothing is open. trak at plateau-1 (`341c3cd`) covers what the host and the modules use: groups that survive a crash whole (`Together`), defaults left out of objects, `List.After`, waits and subscriptions.

## From the minimal harness, 2026-12-20

Nothing blocks. These made it longer than it had to be; the first was answered since by trak's groups (`Together`), which `host` uses:

* **No way to append several items as one.** An event and the state after it belong together, but a crash can fall between two appends. `Bulk` groups the writing, but as documented does not promise all or nothing. Recovery copes: 24 kills at different moments all came back.
* **No flag type.** `enum(no, yes)` works. The kernel's state has nine of them.
* **Item to struct by hand.** `Values()` gives strings by name, and each reader parses them again. A helper that fills a Go struct, and one that makes the map for `Append`, would shorten the reading and writing here.
* **Reading a list of objects is many calls.** `Range` with a type switch, then `Values` and `Created` for each item. Values together with the version is what a reader mostly wants.
* **Small events cost more than they hold.** A recorded piece of a reply is 36 bytes of names and values, and takes about 130 in the file with its line and index. A reply of 160 KB in 10,000 pieces made a file of 1.7 MB.
