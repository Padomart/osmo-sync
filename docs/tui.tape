# Records docs/tui.gif: the terminal UI against the simulated camera (osmo-sync --demo:
# the files of a real Osmo Action 5 Pro and its timing; no Bluetooth, Wi-Fi untouched).
#
#   make gif        # builds bin/osmo-sync, then runs vhs on this file
#
# Needs vhs (https://github.com/charmbracelet/vhs). TestDemoTape in internal/tui replays
# the keys and the Wait lines of this file against the UI, so a change to the UI that
# breaks the recording fails the tests.

Output docs/tui.gif

Set Shell "bash"
Set FontSize 16
Set Width 860
Set Height 560
Set Padding 16
Set TypingSpeed 70ms
Set WaitTimeout 30s

Hide
Type "export PATH=$PWD/bin:$PATH PS1='$ ' && clear"
Enter
Show

# Home
Type "osmo-sync --demo"
Sleep 500ms
Enter
Wait+Screen /Sync new files/
Sleep 2s

# Browse: connects (Bluetooth, the camera's Wi-Fi) and lists the camera
Down
Sleep 700ms
Enter
Wait+Screen /NAME +TYPE +STOR/
Sleep 2s

# Open the burst, then close it
Down 2
Sleep 600ms
Right
Wait+Screen /0135_D_001\.JPG/
Sleep 2.5s
Left
Sleep 1s

# Filter by date, then clear the filter
Type "/"
Sleep 500ms
Type "1204"
Wait+Screen /20261204/
Sleep 2s
Enter
Sleep 800ms
Escape
Sleep 1s

# Select the newest video and the one from the afternoon, download them
Space
Sleep 500ms
Down 3
Sleep 500ms
Space
Wait+Screen /2 selected/
Sleep 1s
Enter
Wait+Screen /Done/
Sleep 2.5s

# Back to the list (now marked downloaded), leave the camera: Wi-Fi comes back
Enter
Sleep 2s
Escape
Wait+Screen /Wi-Fi: usual/
Wait+Screen /Sync new files/
Sleep 1.5s

# Camera control, over Bluetooth only: space is the shutter (start, stop), m picks
# photo mode, then space takes a photo
Type "3"
Wait+Screen /space start recording/
Sleep 2s
Space
Wait+Screen /● REC/
Sleep 3s
Space
Wait+Screen /Recording stopped/
Sleep 1.5s
Type "m"
Wait+Screen /Switch to:/
Sleep 1s
Down
Sleep 600ms
Enter
Wait+Screen /space take photo/
Sleep 1.5s
Space
Wait+Screen /Photo taken/
Sleep 2s
Escape
Wait+Screen /Sync new files/
Sleep 1s
Type "q"
Sleep 1s
