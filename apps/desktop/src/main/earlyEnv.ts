// Must be imported before 'electron' so environment variables are read before
// GTK3/GDK3 initializes on Linux.
//
// Electron renders WebContents via Chromium's own compositor, never via GTK3's
// GtkGLArea. Without GDK_GL=disable on Linux, GTK3 eagerly dlopens libepoxy,
// Mesa libgallium, and libLLVM (~55 MB of unique private RAM + cold-start ELF
// relocation overhead) inside the Electron Browser process.
if (process.platform === 'linux' && !process.env.GDK_GL) {
	process.env.GDK_GL = 'disable';
}
