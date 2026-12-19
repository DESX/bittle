# Scenarios

Each file is a list of steps for `bittle scenario FILE`. Without `--file` it
uses a new trak file and a working folder of its own in the temporary folder,
and prints where. `--scale N` runs every timer N times faster. `bittle
scenario` without a file explains the steps, `bittle help fake` the directives.

    for f in scenarios/*.txt; do bittle scenario "$f" || break; done

12 needs an SSH server on this machine; the rest need only bash.
