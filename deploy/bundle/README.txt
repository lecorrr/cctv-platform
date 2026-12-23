This is everything that the video surveillance platform needs on a server without internet: x86_64, 8 GB of memory,
systemd, OpenSSL 3, and a disk with room for the video.

Who made it? The first time, before you start anything from this folder:

  openssl pkey -pubin -in vendor.pub -outform DER | sha256sum
        has to begin with the key in your contract
  openssl pkeyutl -verify -pubin -inkey vendor.pub -rawin -in SHA256SUMS -sigfile SHA256SUMS.sig
        has to say that the signature is verified
  sha256sum --check --quiet SHA256SUMS
        has to say nothing

Then:

  sudo ./install.sh --check      look whether this server is fit, and change nothing
  sudo ./install.sh              install

An update of what is installed checks all of that by itself:

  sudo cctv update FOLDER        the folder with the unpacked bundle

operating.md is the manual for the administrator of a site, and "cctv" lists what there is to do.
