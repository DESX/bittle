# What Bittle needs from trak

Nothing is open. trak 2.0 as described in its `docs/INTERFACE.md` covers what the engine uses: lists with removal, opening at any version or time, subscriptions, search, defaults in the schema, and `Bulk` for the generator.

To look at when things run for the first time, since it was only read and compiled so far:

* The cost of `Latest()`: the engine calls it often, several times in each turn.
* `Field.Item` for a list of plain values, which the generic `list` view depends on.
