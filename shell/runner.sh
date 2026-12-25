# The far end of a run context: an ordinary bash that the runner starts
# through the chain of hops and keeps for as long as the session needs it. It
# reads one command per line on stdin and writes frames on stdout; nothing has
# to be installed where it runs. Values in commands are escaped for printf %b,
# and - is empty.
#
# Commands                                     Frames
#   I workdir folder prefix words env  init      BITTLE-H b64(workdir LF folder)  ready
#   R id name head tail env script     run       BITTLE-F b64(message)            can't start
#   K id                   kill a program        O id from n LF bytes   output
#   A ask slot n LF bytes  a chunk of an answer  Z id size              output so far
#   Y ask code             the answer's end      X id code size         ended
#   N id code              a program ended       D kb                   free disk space
#   P                      look for asks         Q ask run b64(args) b64(stdin)  a program asks
#
# Nothing waits for a timer. A program that ends, or asks something, says so
# on the runner's stderr (fd 19, BITTLE-N and BITTLE-P), where it can't cut
# into a frame; the runner sends that line back as a command, which wakes the
# read in the main loop. The read's timeout only paces live output and the
# disk check, which also runs at least once a second when commands keep it
# busy. An answer comes in chunk files of ctl/; the asker reads them in order
# and says BITTLE-a for each, so only a few are ever on the way.
set -m
shopt -s nullglob
declare -a PID OUT NAME SENT SEEN HEAD TAIL KILLAT
D= V= DFAT=0 TICK=0 LIVE=32768 FULL=0
exec 19>&2
dd if=/dev/null of=/dev/null iflag=fullblock 2>/dev/null && FULL=1

# dec puts a command's value in V.
dec() {
  V=
  [ "$1" = - ] || printf -v V %b "$1"
}
enc() { base64 | tr -d '\r\n'; }

# take copies exactly n bytes of stdin to a file. bash's read takes a pipe a
# byte at a time and head -c reads ahead, so dd does it: whole with GNU's
# fullblock, else a read at a time, counted from what dd reports.
take() { # n file
  if ((FULL)); then
    dd bs="$1" count=1 iflag=fullblock of="$2" 2>/dev/null
    return
  fi
  local left=$1 got
  : > "$2"
  while ((left > 0)); do
    got=$(dd bs="$left" count=1 2>&1 >> "$2" | sed -n 's/^\([0-9]*\) bytes.*/\1/p')
    ((got > 0)) || return 1
    left=$((left - got))
  done
}

fail() {
  printf 'BITTLE-F %s\n' "$(printf %s "$1" | enc)"
  exit 1
}

# cleanup kills what an earlier runner left running in this folder: each
# program's group, if that group still runs that program.
cleanup() {
  local f pg p args
  for f in "$D"/run/*.pid; do
    read -r pg p < "$f"
    args=
    if [[ $pg =~ ^[0-9]+$ && $p =~ ^[0-9]+$ ]]; then
      if [ -d /proc/self ]; then
        [ -r "/proc/$p/cmdline" ] && args=$(tr '\0' ' ' < "/proc/$p/cmdline")
      else
        args=$(ps -o args= -p "$p" 2>/dev/null)
      fi
      [[ $args == *"${f%.pid}.sh"* ]] && kill -KILL -- "-$pg" 2>/dev/null
    fi
    rm -f -- "$f"
  done
}

init() {
  local wd folder prefix words skip top kv
  dec "$1" && wd=$V
  dec "$2" && folder=$V
  dec "$3" && prefix=$V
  dec "$4" && words=${V//$'\n'/|}
  case $wd in
    '' | '~') wd=${HOME:-/} ;;
    '~/'*) wd=$HOME/${wd:2} ;;
  esac
  cd -- "$wd" 2>/dev/null || fail "the working directory $wd can't be opened"
  wd=$PWD
  [ "$wd" = / ] && wd=
  D=$wd/$folder
  case /$folder/ in
    //|*/./*|*/../*) fail "the folder '$folder' is not a plain path below the working directory" ;;
  esac
  mkdir -p -- "$D/out" "$D/run" "$D/ctl" "$D/bin" 2>/dev/null ||
    fail "the folder $D can't be made"
  # One runner per folder: another one's jobs would be killed below. A
  # runner of the same session that lost its connection lets go once its
  # input ends, so wait a little for it.
  if command -v flock >/dev/null 2>&1; then
    exec 9>"$D/lock"
    flock -w 10 9 || fail "the folder $D is in use by another runner; each session needs its own"
  fi
  top=$wd/${folder%%/*}
  [ -e "$top/.gitignore" ] || printf '*\n' > "$top/.gitignore"
  rm -f -- "$D"/ctl/*
  cleanup
  dec "$5"
  while IFS= read -r kv; do
    [ -n "$kv" ] && export "$kv"
  done <<< "$V"
  [ -n "$words" ] && skip="case \$1 in $words) exit 0 ;; esac"
  {
    printf '#!/usr/bin/env bash\n%s\n' "$skip"
    cat <<'STUB'
# Sends one command to the host and prints its answer as it comes.
ctl=$BITTLE_DIR/ctl id=$$-$RANDOM$RANDOM in=-
for a in "$@"; do [ "$a" = - ] && in=; done
mkfifo -- "$ctl/$id.res" || exit 1
trap 'rm -f -- "$ctl/$id".*; { echo "BITTLE-g $id" >&19; } 2>/dev/null' EXIT
exec 18<> "$ctl/$id.res" # open both ways, so no answer can be lost
{
  printf '%s\n' "${BITTLE_RUN:-0}"
  for a in "$@"; do printf '%s\0' "$a"; done | base64 | tr -d '\r\n'
  echo
  if [ -z "$in" ]; then base64 | tr -d '\r\n'; echo; else echo -; fi
} > "$ctl/$id.tmp" || exit 1
mv -- "$ctl/$id.tmp" "$ctl/$id.req"
{ echo BITTLE-P >&19; } 2>/dev/null
while :; do
  # The timeout is only there to notice that the runner is gone.
  until IFS= read -r -t 5 n <&18; do
    if ! kill -0 "$BITTLE_RUNNER" 2>/dev/null; then
      echo "the runner is gone" >&2
      exit 1
    fi
  done
  case $n in E*) exit "${n#E }" ;; esac
  cat -- "$ctl/$id.$n" || exit 1
  { echo "BITTLE-a $id" >&19; } 2>/dev/null
done
STUB
  } > "$D/bin/$prefix" && chmod +x "$D/bin/$prefix" ||
    fail "the command $D/bin/$prefix can't be made"
  export BITTLE_DIR=$D BITTLE_RUNNER=$$ PATH=$D/bin:$PATH
  # The words do nothing in bash, so they start no program.
  [ -n "$words" ] && eval "$prefix() { case \$1 in $words) return 0 ;; esac; command $prefix \"\$@\"; }" 2>/dev/null &&
    export -f "$prefix" 2>/dev/null
  printf 'BITTLE-H %s\n' "$(printf '%s\n%s' "$PWD" "$D" | enc)"
}

run() {
  local id=$1 script=$D/run/$2.sh env
  NAME[id]=$2 OUT[id]=$D/out/$2.txt HEAD[id]=$3 TAIL[id]=$4 SENT[id]=0 SEEN[id]=0 KILLAT[id]=0
  # A program may have cleaned up more than it meant to.
  [ -d "$D/out" ] && [ -d "$D/run" ] && [ -d "$D/ctl" ] || mkdir -p -- "$D/out" "$D/run" "$D/ctl"
  dec "$5" && env=$V
  dec "$6"
  printf %s "$V" > "$script"
  # A fresh file: a link a program left at this name (hard or symbolic) is
  # removed, not written through, and noclobber refuses one put back meanwhile.
  rm -f -- "${OUT[id]}"
  (set -C; : > "${OUT[id]}") 2>/dev/null || { reply "E $id the output file ${OUT[id]} can't be made"; return; }
  {
    set +m      # one process group for all of it
    trap : TERM # outlive a kill of the group, to report the program's exit code
    while IFS= read -r kv; do
      [ -n "$kv" ] && export "$kv"
    done <<< "$env"
    BITTLE_RUN=$id "$BASH" "$script" > "${OUT[id]}" 2>&1 < /dev/null &
    p=$!
    printf '%s %s\n' "$BASHPID" "$p" > "$D/run/$2.pid"
    while wait "$p"; code=$?; ((code > 128)) && kill -0 "$p" 2>/dev/null; do :; done
    echo "BITTLE-N $id $code" >&19
    exit $code
  } 9>&- & # the folder's lock stays the runner's: a job left behind must not hold it
  PID[id]=$!
}

# send sends n bytes of a program's output from an offset; exactly n, even if
# the file shrank meanwhile.
send() {
  printf 'O %s %s %s\n' "$1" "$2" "$3"
  { tail -c +$(($2 + 1)) "${OUT[$1]}" | head -c "$3"; cat /dev/zero; } 2>/dev/null | head -c "$3"
}

# small sends all the output of a program that printed little, without
# starting a single process. It fails if there is much output, or a zero byte.
small() {
  local LC_ALL=C data= id=$1
  ((SEEN[id] == 0)) && [ -f "${OUT[id]}" ] || return 1
  IFS= read -r -d '' -n 16384 data < "${OUT[id]}" && return 1
  ((${#data} < 16384)) || return 1
  SENT[id]=${#data} SEEN[id]=${#data}
  ((${#data})) && printf 'O %s 0 %s\n%s' "$id" "${#data}" "$data"
  return 0
}

# progress reports output that came since the last time: all of the head,
# then at most LIVE bytes a tick, the newest.
progress() {
  local id=$1 size from n
  [ -f "${OUT[id]}" ] || return 0
  size=$(wc -c < "${OUT[id]}")
  size=${size//[^0-9]/}
  [ -n "$size" ] && ((size > SEEN[id])) || return 0
  from=${SENT[id]}
  ((from >= HEAD[id] && size - from > LIVE)) && from=$((size - LIVE))
  n=$((size - from))
  ((n > LIVE)) && n=$LIVE
  send "$id" "$from" "$n"
  SENT[id]=$((from + n)) SEEN[id]=$size
  printf 'Z %s %s\n' "$id" "$size"
}

ended() { # id code: send the end of the output, and the end
  local id=$1 from
  [ -n "${PID[id]}" ] || return 0
  wait "${PID[id]}" 2>/dev/null
  small "$id" || {
    progress "$id"
    from=$((SEEN[id] - TAIL[id]))
    ((from < SENT[id])) && from=${SENT[id]}
    ((SEEN[id] > from)) && send "$id" "$from" $((SEEN[id] - from))
  }
  printf 'X %s %s %s\n' "$id" "$2" "${SEEN[id]}"
  rm -f -- "$D/run/${NAME[id]}.pid"
  unset "PID[id]" "OUT[id]" "NAME[id]" "SENT[id]" "SEEN[id]" "HEAD[id]" "TAIL[id]" "KILLAT[id]"
}

jobs_step() {
  local id kb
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
  if ((SECONDS >= DFAT)); then
    DFAT=$((SECONDS + 5))
    { read -r _ && read -r _ _ _ kb _; } < <(df -Pk "$D" 2>/dev/null)
    [[ $kb =~ ^[0-9]+$ ]] && printf 'D %s\n' "$kb"
  fi
}

asks() {
  local q run args in
  for q in "$D"/ctl/*.req; do
    { IFS= read -r run; IFS= read -r args; IFS= read -r in; } < "$q"
    rm -f -- "$q"
    q=${q##*/}
    printf 'Q %s %s %s %s\n' "${q%.req}" "$run" "${args:--}" "${in:--}"
  done
}

# tell writes a line to an asker. Opened both ways it never blocks, even if
# the asker is gone.
tell() { [ -p "$D/ctl/$1.res" ] && printf '%s\n' "$2" 1<> "$D/ctl/$1.res"; }

chunk() { # ask slot n, then n bytes; a gone asker's are dropped
  if [ -p "$D/ctl/$1.res" ]; then
    take "$3" "$D/ctl/$1.$2" && tell "$1" "$2"
  else
    take "$3" /dev/null
  fi
}

stop() { # kill a program and everything it started: ask first, force later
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
    R) run "$@" ;;
    K) stop "$@" ;;
    A) chunk "$@" ;;
    Y) tell "$1" "E $2" ;;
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
    break # the host closed the connection
  fi
  if [ -n "$D" ]; then
    asks
    # When a tick passed, or a second while commands keep the loop busy.
    if ((${#PID[@]})) && ((code > 128 || SECONDS >= TICK)); then
      TICK=$((SECONDS + 1))
      jobs_step
    fi
  fi
done
# The host is gone: end every program, by force after 2 seconds.
signal() { for id in "${!PID[@]}"; do kill -"$1" -- "-${PID[id]}" 2>/dev/null; done; }
signal TERM
for ((i = 0; i < 20; i++)); do
  live=0
  for id in "${!PID[@]}"; do kill -0 -- "-${PID[id]}" 2>/dev/null && live=1; done
  ((live)) || break
  sleep 0.1
done
signal KILL
exit 0
