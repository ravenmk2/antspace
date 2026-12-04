# All paths and file names arrive as argv. Run with the normal execution identity.
set -efu
action=$1
directory=$2
stage=$3
name=$4
root=$5
shift 5

# Pin each parent by entering it before creating the next child. A physical
# path mismatch means the workspace tree changed or traversed a symbolic link.
cd -P -- "$root"
[ "$(pwd -P)" = "$root" ] || exit 61
remaining=${directory#"$root"}
while [ -n "$remaining" ]; do
    remaining=${remaining#/}
    part=${remaining%%/*}
    [ -n "$part" ] || exit 61
    if [ "$action" = publish ] && [ ! -e "$part" ]; then
        mkdir -- "$part" 2>/dev/null || [ -d "$part" ] || exit 61
    fi
    [ ! -L "$part" ] && cd -P -- "./$part" || exit 61
    remaining=${remaining#"$part"}
done
[ "$(pwd -P)" = "$directory" ] || exit 61

if [ "$action" = snapshot ]; then
    [ -f "./$name" ] && [ ! -L "./$name" ] || exit 62
    limit=$1
    exec 8<"./$name"
    [ -f "/proc/$$/fd/8" ] && [ "$(readlink -f "/proc/$$/fd/8")" = "$directory/$name" ] || exit 62
    head -c "$((limit + 1))" <&8 > "$stage/file" || exit 62
    size=$(wc -c < "$stage/file")
    [ "$size" -le "$limit" ] || exit 63
    printf '%s\n' "$size"
    exit 0
fi

[ "$action" = publish ] || exit 61
stem=$1
extension=$2
digest=$3
temp=$(mktemp -- .antspace-download.XXXXXXXXXX)
trap 'rm -f -- "$temp"' EXIT
cp -- "$stage/file" "$temp"
actual=$(sha256sum -- "$temp")
[ "${actual%% *}" = "$digest" ] || exit 64

candidate=$name
index=0
while ! ln -T -- "$temp" "./$candidate" 2>/dev/null; do
    [ -e "./$candidate" ] || [ -L "./$candidate" ] || exit 65
    index=$((index + 1))
    candidate="$stem ($index)$extension"
done
printf '%s\n' "$candidate"
