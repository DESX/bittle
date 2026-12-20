# The far end of a run context: an ordinary bash that the engine starts through
# the chain of hops and keeps for as long as the session needs it. It reads one
# command per line on stdin and writes frames on stdout; nothing has to be
# installed where it runs. Values in commands are escaped for printf %b, and -
# is empty.
#
# Commands                                 Frames
#   I workdir folder prefix                  BITTLE-H b64(workdir LF folder)   ready
#   C id script            bash -n           BITTLE-F b64(message)             can't start
#   R id name head tail script  run          E id code b64(text)     answer to C, G, W
#   K id                   kill a script     S id pid                started
#   A id code b64          answer a request  O id n LF bytes         first output
#   G id path max          read a file       Z id size               output so far
#   W id path mode text    write a file      T id n LF bytes         last output
#   N id code              a script ended    X id code size          ended
#   P                      look for requests Q id run payload        a script asks
#
# Nothing waits for a timer. A script that ends, or asks something, says so on
# the runner's stderr (fd 19, BITTLE-N and BITTLE-P), where it can't cut into a
# frame; the engine sends that line back as a command, which wakes the read in
# the main loop. The read's timeout only paces live output.
set -m
shopt -s nullglob
declare -a PID OUT SENT SEEN HEAD TAIL KILLAT
D= V=
exec 19>&2

# dec puts a command's value in V.
dec() {
  V=
  [ "$1" = - ] || printf -v V %b "$1"
}
enc() { base64 | tr -d '\r\n'; }

fail() {
  printf 'BITTLE-F %s\n' "$(printf %s "$1" | enc)"
  exit 1
}

init() {
  local wd folder prefix top
  dec "$1" && wd=$V
  dec "$2" && folder=$V
  dec "$3" && prefix=$V
  case $wd in
    '' | '~') wd=${HOME:-/} ;;
    '~/'*) wd=$HOME/${wd:2} ;;
  esac
  cd -- "$wd" 2>/dev/null || fail "the working directory $wd can't be opened"
  wd=$PWD
  [ "$wd" = / ] && wd=
  D=$wd/$folder
  mkdir -p -- "$D/out" "$D/run" "$D/ctl" "$D/bin" "$D/tasks" 2>/dev/null ||
    fail "the folder $D can't be made"
  top=$wd/${folder%%/*}
  [ -e "$top/.gitignore" ] || printf '*\n' > "$top/.gitignore"
  rm -f -- "$D"/ctl/*
  cat > "$D/bin/$prefix" <<'STUB'
#!/usr/bin/env bash
# Sends one command to the engine and prints the answer.
[ "$1" = start ] && exit 0
ctl=$BITTLE_DIR/ctl
id=$$-$RANDOM$RANDOM
payload=$(for a in "$@"; do
  if [ "$a" = - ]; then cat; else printf %s "$a"; fi
  printf '\0'
done | base64 | tr -d '\r\n')
mkfifo -- "$ctl/$id.res" || exit 1
trap 'rm -f -- "$ctl/$id.res"' EXIT
exec 18<> "$ctl/$id.res" # open both ways, so the answer can't be lost
printf '%s\n%s\n' "${BITTLE_RUN:-0}" "${payload:--}" > "$ctl/$id.tmp" || exit 1
mv -- "$ctl/$id.tmp" "$ctl/$id.req"
{ echo BITTLE-P >&19; } 2>/dev/null
# The timeout is only there to notice that the engine is gone.
until IFS= read -r -t 5 code <&18; do
  if ! kill -0 "$BITTLE_RUNNER" 2>/dev/null; then
    echo "the engine is gone" >&2
    exit 1
  fi
done
IFS= read -r text <&18
[ "$text" = - ] || printf %s "$text" | base64 -d
exit "$code"
STUB
  chmod +x "$D/bin/$prefix" || fail "the command $D/bin/$prefix can't be made"
  export BITTLE_DIR=$D BITTLE_RUNNER=$$ PATH=$D/bin:$PATH
  # Every script begins with the start call, so in bash it starts no program.
  eval "$prefix() { [ \"\$1\" = start ] || command $prefix \"\$@\"; }" 2>/dev/null &&
    export -f "$prefix" 2>/dev/null
  printf 'BITTLE-H %s\n' "$(printf '%s\n%s' "$PWD" "$D" | enc)"
}

check() {
  local out code
  dec "$2"
  # A copy of the runner reads the script without running it, which starts no
  # program. Only if it objects, bash -n says what is wrong.
  out=$(eval "set -n"$'\n'"$V" 2>&1)
  code=$?
  if ((code)) || [ -n "$out" ]; then
    out=$("$BASH" -n <<< "$V" 2>&1)
    code=$?
  fi
  [ -n "$out" ] && out=$(printf %s "$out" | enc)
  printf 'E %s %s %s\n' "$1" "$code" "$out"
}

# A path in a command is relative to the session's folder.
get() {
  dec "$2"
  if [ -f "$D/$V" ]; then
    printf 'E %s 0 %s\n' "$1" "$(head -c "$3" "$D/$V" | enc)"
  else
    printf 'E %s 1 \n' "$1"
  fi
}

put() {
  local f code=0
  dec "$2"
  f=$D/$V
  if [ "$3" != new ] || [ ! -e "$f" ]; then
    dec "$4"
    { printf %s "$V" > "$f"; } 2>/dev/null || code=1
  fi
  printf 'E %s %s \n' "$1" "$code"
}

run() {
  local id=$1 script=$D/run/$2.sh
  OUT[id]=$D/out/$2.txt HEAD[id]=$3 TAIL[id]=$4 SENT[id]=0 SEEN[id]=0 KILLAT[id]=0
  # A script may have cleaned up more than it meant to.
  [ -d "$D/out" ] && [ -d "$D/run" ] && [ -d "$D/ctl" ] || mkdir -p -- "$D/out" "$D/run" "$D/ctl"
  dec "$5"
  printf %s "$V" > "$script"
  : > "${OUT[id]}"
  {
    set +m      # one process group for all of it
    trap : TERM # outlive a kill of the group, to report the script's exit code
    BITTLE_RUN=$id "$BASH" "$script" > "${OUT[id]}" 2>&1 < /dev/null
    code=$?
    echo "BITTLE-N $id $code" >&19
    exit $code
  } &
  PID[id]=$!
  printf 'S %s %s\n' "$id" "${PID[id]}"
}

# small sends all the output of a script that printed little, without starting
# a single process. It fails if there is much output, or a zero byte in it.
small() {
  local LC_ALL=C data= id=$1
  ((SEEN[id] == 0 && HEAD[id] >= 16384)) && [ -f "${OUT[id]}" ] || return 1
  IFS= read -r -d '' -n 16384 data < "${OUT[id]}" && return 1
  ((${#data} < 16384)) || return 1
  SENT[id]=${#data} SEEN[id]=${#data}
  ((${#data})) && printf 'O %s %s\n%s' "$id" "${#data}" "$data"
  return 0
}

slash() { # id from count: the bytes of a script's output after from
  tail -c +$(($2 + 1)) "${OUT[$1]}" | head -c "$3"
}

# progress reports output that came since the last time.
progress() {
  local id=$1 size n
  [ -f "${OUT[id]}" ] || return 0
  size=$(wc -c < "${OUT[id]}")
  size=${size//[^0-9]/}
  [ -n "$size" ] && ((size > SEEN[id])) || return 0
  if ((SENT[id] < HEAD[id])); then
    n=$(((size < HEAD[id] ? size : HEAD[id]) - SENT[id]))
    printf 'O %s %s\n' "$id" "$n"
    slash "$id" "${SENT[id]}" "$n"
    SENT[id]=$((SENT[id] + n))
  fi
  SEEN[id]=$size
  printf 'Z %s %s\n' "$id" "$size"
}

ended() { # id code: send what is left of the output, and the end
  local id=$1 n
  [ -n "${PID[id]}" ] || return 0
  wait "${PID[id]}" 2>/dev/null
  small "$id" || {
    progress "$id"
    n=$((SEEN[id] - SENT[id]))
    ((n > TAIL[id])) && n=${TAIL[id]}
    if ((n > 0)) && [ -f "${OUT[id]}" ]; then
      printf 'T %s %s\n' "$id" "$n"
      slash "$id" $((SEEN[id] - n)) "$n"
    fi
  }
  printf 'X %s %s %s\n' "$id" "$2" "${SEEN[id]}"
  unset "PID[id]" "OUT[id]" "SENT[id]" "SEEN[id]" "HEAD[id]" "TAIL[id]" "KILLAT[id]"
}

jobs_step() {
  local id
  for id in "${!PID[@]}"; do
    if kill -0 "${PID[id]}" 2>/dev/null; then
      progress "$id"
      if ((KILLAT[id] > 0 && SECONDS >= KILLAT[id])); then
        kill -KILL -- "-${PID[id]}" 2>/dev/null
      fi
    else # its report is still on its way, or nobody was left to send one
      wait "${PID[id]}" 2>/dev/null
      ended "$id" $?
    fi
  done
}

requests() {
  local q from payload
  for q in "$D"/ctl/*.req; do
    { IFS= read -r from; IFS= read -r payload; } < "$q"
    rm -f -- "$q"
    q=${q##*/}
    printf 'Q %s %s %s\n' "${q%.req}" "$from" "$payload"
  done
}

answer() { # in the background: if the asker is gone, nobody opens the pipe
  [ -p "$D/ctl/$1.res" ] && { printf '%s\n%s\n' "$2" "$3" > "$D/ctl/$1.res"; } &
}

stop() { # kill a script and everything it started: ask first, force later
  [ -n "${PID[$1]}" ] || return 0
  kill -TERM -- "-${PID[$1]}" 2>/dev/null
  ((KILLAT[$1])) || KILLAT[$1]=$((SECONDS + 3))
}

handle() {
  local IFS=' '
  set -- $1
  local op=$1
  shift
  case $op in
    I) init "$@" ;;
    C) check "$@" ;;
    R) run "$@" ;;
    K) stop "$@" ;;
    A) answer "$@" ;;
    G) get "$@" ;;
    W) put "$@" ;;
    N) ended "$@" ;;
  esac
}

pending=
while :; do
  wait_for=5
  ((${#PID[@]})) && wait_for=0.15
  IFS= read -r -t $wait_for line
  code=$?
  if ((code == 0)); then
    line=$pending$line
    pending=
    handle "${line%$'\r'}"
  elif ((code > 128)); then
    pending+=$line
  else
    break # the engine closed the connection
  fi
  if [ -n "$D" ]; then
    requests
    # Only when a tick passed: at full speed the end of a script is all that matters.
    ((code > 128 && ${#PID[@]})) && jobs_step
  fi
done
for id in "${!PID[@]}"; do
  kill -TERM -- "-${PID[id]}" 2>/dev/null
done
exit 0
