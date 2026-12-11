# Test streams

Synthetic H.264 streams made with FFmpeg's `testsrc2` pattern (no camera footage), in the form of the
camera's live preview: High profile, 4:2:0, no B-frames, Annex B, an access-unit delimiter before each
frame so that the tests can split them.

```bash
ffmpeg -f lavfi -i testsrc2=size=1280x720:rate=30:duration=1 -c:v libx264 -profile:v high -level 3.2 \
  -pix_fmt yuv420p -bf 0 -g 15 -keyint_min 15 -sc_threshold 0 -crf 35 \
  -x264-params aud=1:sliced-threads=0:threads=1 -f h264 testsrc-720p.h264
ffmpeg -f lavfi -i testsrc2=size=960x720:rate=30:duration=0.1 -c:v libx264 -profile:v high \
  -pix_fmt yuv420p -bf 0 -g 30 -crf 40 -x264-params aud=1:sliced-threads=0:threads=1 \
  -f h264 testsrc-960x720.h264
```

`testsrc-720p.h264`: 30 frames of 1280×720 (video mode), a keyframe every 15. `testsrc-960x720.h264`: 3
frames of 960×720 (the photo-mode preview size), to test a change of picture size.
