# The hao installer on a pretend Mac with a replayed job: nothing in it touches a drive. From the repository's top:
#   vhs docs/tapes/installer.tape
# and, for the picture in the README (800 wide, three times the speed, under 1 MB):
#   ffmpeg -i installer.mp4 -vf "setpts=PTS/3,fps=5,scale=800:-1:flags=lanczos,split[a][b];[a]palettegen=max_colors=32:stats_mode=diff[p];[b][p]paletteuse=dither=none:diff_mode=rectangle" docs/images/installer.gif
Output installer.mp4
Require go
Set Shell zsh
Set FontSize 16
Set Width 1600
Set Height 960
Set Padding 40
Set Theme { "background": "#101417", "foreground": "#F3F5F6" }
Set Framerate 30
Hide
Type "export PS1='$ '; unset NO_COLOR HAO_REDUCED_MOTION; go -C src/installer/hao-tui build -o $PWD/hao-next ./cmd/hao-next && clear" Enter
Sleep 30s
Type "./hao-next --theme hao --speed 40" Enter
Show
Sleep 3s
Enter
Sleep 1500ms
Enter
Sleep 2s
Enter
Sleep 800ms
Type "disk4"
Sleep 300ms
Enter
Sleep 1500ms
Type "hao"
Enter
Sleep 18s
Type "v"
Sleep 27s
Sleep 24s
Hide
Type "q"
Type "rm hao-next" Enter
