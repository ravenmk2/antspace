# All paths and file names arrive as argv. Run with the normal execution identity.
set -efu
action=$1
directory=$2
stage=$3
name=$4
shift 4

# Use the normal sandbox identity and pin the directory before publishing.
if [ "$action" = publish ]; then
    mkdir -p -- "$directory" || exit 61
fi
cd -P -- "$directory" || exit 61

if [ "$action" = snapshot ]; then
    [ -f "./$name" ] || exit 62
    limit=$1
    exec 8<"./$name"
    [ -f "/proc/$$/fd/8" ] || exit 62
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
