fn main() {
    // Embed the Windows icon resource bundled in this repository's assets directory.
    #[cfg(windows)]
    {
        println!("cargo:rerun-if-changed=../../assets/icons/app.rc");
        println!("cargo:rerun-if-changed=../../assets/icons/icon.ico");
        let _ = embed_resource::compile("../../assets/icons/app.rc", embed_resource::NONE);
    }
}
